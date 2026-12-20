package engine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/state"
)

// refusing is a runner that a usage limit refuses while OUT/reset exists: it writes the
// file's text as meta.json's not_before (none when empty) and exits 76. OUT/starts
// gets a line per start.
const refusing = `echo >> "$OUT/starts"
[ -f "$OUT/reset" ] || exit 0
r=$(cat "$OUT/reset")
[ -z "$r" ] || echo "{\"not_before\": $r}" > "$BERIMBAU_RUN_DIR/meta.json"
exit 76`

// limited is a bench whose runner is refusing, on a fake clock the test moves.
func limited(t *testing.T) (*bench, *idstest.FakeClock) {
	t.Helper()
	b := newBench(t, untimedBoard, map[string]string{"agents/work": refusing})
	clock := idstest.NewFakeClock(time.Now())
	b.deps.Clock = clock
	return b, clock
}

// resetIn makes the runner say the limit resets d from now.
func (b *bench) resetIn(clock *idstest.FakeClock, d time.Duration) {
	write(b.t, filepath.Join(b.out, "reset"), strconv.FormatInt(clock.Now().Add(d).Unix(), 10))
}

func (b *bench) lift() {
	if err := os.Remove(filepath.Join(b.out, "reset")); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) starts() int { return strings.Count(b.read("starts"), "\n") }

func (b *bench) limitedRuns(card string) int {
	return len(dataOf[event.RunEndedData](b.t, b.view(card), event.RunLimited))
}

// waiting ticks until card has n run_limited events in a row and nothing open.
func (b *bench) waiting(card string, n int) state.Card {
	b.t.Helper()
	// Not until: a card that is refused again and again never stops making progress.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b.tick()
		c := b.view(card).Card
		if c.Limits == n && len(c.Open) == 0 {
			return c
		}
		if c.Limits > n || time.Now().After(end) {
			b.t.Fatalf("card never got %d limits: limits %d, status %s, %d starts", n, c.Limits, c.Status, b.starts())
		}
	}
}

// stands makes passes ticks, a minute apart, and fails if one adds an event or starts
// an agent.
func (b *bench) stands(card string, clock *idstest.FakeClock, passes int) {
	b.t.Helper()
	events, starts := len(b.view(card).Records), b.starts()
	for range passes {
		clock.Advance(time.Minute)
		b.tick()
	}
	if e, s := len(b.view(card).Records), b.starts(); e != events || s != starts {
		b.t.Fatalf("%d passes added %d events and %d starts", passes, e-events, s-starts)
	}
	if h := b.view(card).Hold; h == nil || h.Reason != engine.HoldUsageWait {
		b.t.Fatalf("hold %+v, want usage_wait", h)
	}
}

func TestLimitThenResetThenDone(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	card := b.newCard("").ID
	c := b.waiting(card, 1)
	if c.Status != state.Idle || c.Attempts != 0 || b.limitedRuns(card) != 1 {
		t.Fatalf("status %s, attempts %d, %d run_limited", c.Status, c.Attempts, b.limitedRuns(card))
	}
	v := b.view(card)
	if want := "`berimbau back " + card + ` "<reason>"` + "` runs it now"; v.Hold == nil || !strings.Contains(v.Hold.Detail, want) {
		t.Fatalf("hold %+v", v.Hold)
	}
	if items := b.inbox(b.deps); len(items) == 0 {
		t.Fatal("the waiting card is not in the inbox")
	}
	b.stands(card, clock, 290)
	b.lift()
	clock.Advance(time.Hour)
	c = b.until(card, "done", is(state.Done))
	if c.Attempts != 0 || c.Limits != 0 || b.starts() != 2 {
		t.Fatalf("attempts %d, limits %d, %d starts", c.Attempts, c.Limits, b.starts())
	}
}

// The card runs 2 minutes after the reset, also when the refusal names a reset that has
// just passed: this machine's clock may run ahead of the one that named it.
func TestUsageWaitKeepsAMarginAfterTheReset(t *testing.T) {
	t.Parallel()
	for name, reset := range map[string]time.Duration{"ahead": time.Hour, "30s past": -30 * time.Second} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, clock := limited(t)
			now := time.Now().Truncate(time.Second)
			clock.Set(now)
			b.resetIn(clock, reset)
			card := b.newCard("").ID
			b.waiting(card, 1)
			runs := now.Add(reset + 2*time.Minute)
			v := b.view(card)
			if want := "runs again after " + runs.Format("2006-01-02 15:04 MST") + ";"; v.Hold == nil || !strings.Contains(v.Hold.Detail, want) {
				t.Fatalf("hold %+v, want %q", v.Hold, want)
			}
			b.lift()
			events := len(v.Records)
			for _, at := range []time.Time{now.Add(max(reset, 0)), runs.Add(-time.Second)} {
				clock.Set(at)
				b.tick()
				if e, s := len(b.view(card).Records), b.starts(); e != events || s != 1 {
					t.Fatalf("%s before the run: %d new events, %d starts", runs.Sub(at), e-events, s)
				}
			}
			clock.Set(runs)
			b.until(card, "done", is(state.Done))
			if b.starts() != 2 {
				t.Fatalf("%d starts", b.starts())
			}
		})
	}
}

func TestUsageWaitSurvivesRestart(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	card := b.newCard("").ID
	b.waiting(card, 1)
	// Every tick of the bench is a new engine on the same directory; one that shares
	// no memory with the first also holds.
	b.deps.Memo = nil
	b.stands(card, clock, 3)
}

func TestSecondLimitWaitsAgain(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, time.Hour)
	card := b.newCard("").ID
	for n := 1; n <= 3; n++ {
		b.waiting(card, n)
		b.stands(card, clock, 2)
		b.resetIn(clock, 2*time.Hour) // what the next refusal says
		clock.Advance(time.Hour)
	}
	c := b.until(card, "awaiting_human", is(state.AwaitingHuman))
	if b.limitedRuns(card) != 3 || b.starts() != 4 || c.Limits != 0 {
		t.Fatalf("%d run_limited, %d starts, limits %d", b.limitedRuns(card), b.starts(), c.Limits)
	}
}

func TestDoneRunResetsTheLimitCount(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, time.Hour)
	card := b.newCard("").ID
	b.waiting(card, 1)
	b.lift()
	clock.Advance(time.Hour + 2*time.Minute)
	if c := b.until(card, "done", is(state.Done)); c.Limits != 0 {
		t.Fatalf("limits %d", c.Limits)
	}
}

func TestLimitWithoutResetAsksAPerson(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	for name, reset := range map[string]string{
		"absent": "", "zero": "0", "negative": "-5", "string": `"later"`, "fraction": "1e10",
		"at the margin": strconv.FormatInt(now.Unix()-120, 10), "past the margin": strconv.FormatInt(now.Unix()-121, 10),
		"nine days": strconv.FormatInt(now.Add(9*24*time.Hour).Unix(), 10),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, clock := limited(t)
			clock.Set(now)
			write(t, filepath.Join(b.out, "reset"), reset)
			card := b.newCard("").ID
			b.until(card, "awaiting_human", is(state.AwaitingHuman))
			if n := b.limitedRuns(card); n != 0 {
				t.Fatalf("%d run_limited", n)
			}
		})
	}
}

func TestBackEndsUsageWait(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	card := b.newCard("").ID
	b.waiting(card, 1)
	b.lift()
	c, err := b.engine().Back(ctx, card, "go now", "")
	if err != nil || c.Limits != 0 {
		t.Fatalf("back: limits %d, %v", c.Limits, err)
	}
	b.until(card, "done", is(state.Done))
}

func TestStopAndCancelEndUsageWait(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	stopped, cancelled := b.newCard("").ID, b.newCard("").ID
	b.waiting(stopped, 1)
	b.waiting(cancelled, 1)
	if c, err := b.engine().Stop(ctx, stopped, "no"); err != nil || c.Status != state.Stopped {
		t.Fatalf("stop: %s, %v", c.Status, err)
	}
	if h := b.view(stopped).Hold; h != nil {
		t.Fatalf("the stopped card still holds: %+v", h)
	}
	if items := b.inbox(b.deps); slices.Contains(items["blocked"], stopped) {
		t.Fatalf("the stopped card is also blocked: %v", items)
	}
	if c, err := b.engine().Cancel(ctx, cancelled, "no"); err != nil || c.Status != state.Cancelled {
		t.Fatalf("cancel: %s, %v", c.Status, err)
	}
	b.refuses(`no card "zzzzzzzz"`, func() error { _, err := b.engine().Back(ctx, "zzzzzzzz", "go", ""); return err })
}

func TestClockStepDuringUsageWait(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	card := b.newCard("").ID
	b.waiting(card, 1)
	clock.Advance(-time.Hour)
	b.stands(card, clock, 2)
	b.lift()
	clock.Advance(7 * time.Hour)
	b.until(card, "done", is(state.Done))
	if b.starts() != 2 {
		t.Fatalf("%d starts", b.starts())
	}

	b.resetIn(clock, 5*time.Hour)
	other := b.newCard("").ID
	b.waiting(other, 1)
	b.lift()
	clock.Advance(-9 * 24 * time.Hour)
	b.until(other, "done", is(state.Done))
}

func TestOtherCheckoutTakesWaitingCard(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	d := b.checkout()
	card := b.newCard("").ID
	b.waiting(card, 1)
	b.lift()
	if _, err := engine.Open(d).Take(ctx, card); err != nil {
		t.Fatal(err)
	}
	v, err := engine.Open(d).Card(ctx, card)
	if err != nil || v.Hold != nil || v.Card.Limits != 0 {
		t.Fatalf("hold %+v, limits %d, %v", v.Hold, v.Card.Limits, err)
	}
}

func TestMissingMetaDoesNotHold(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(string) error{
		"removed": os.Remove,
		"corrupt": func(p string) error { return os.WriteFile(p, []byte("{"), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, clock := limited(t)
			b.resetIn(clock, 5*time.Hour)
			card := b.newCard("").ID
			c := b.waiting(card, 1)
			b.lift()
			if err := spoil(filepath.Join(b.root, ".berimbau", "runs", card, c.LastRun.ID, "meta.json")); err != nil {
				t.Fatal(err)
			}
			b.until(card, "done", is(state.Done))
		})
	}
}

func TestLimitedRunCrashRecordedOnce(t *testing.T) {
	t.Parallel()
	b, clock := limited(t)
	b.resetIn(clock, 5*time.Hour)
	crashes := 0
	b.hook = func(point string) {
		if point == "before "+string(event.RunLimited) && crashes == 0 {
			crashes++
			panic(crash(point))
		}
	}
	card := b.newCard("").ID
	for end := time.Now().Add(20 * time.Second); b.view(card).Card.Limits == 0; time.Sleep(20 * time.Millisecond) {
		survive(func() { b.tick() })
		if time.Now().After(end) {
			t.Fatal("never recorded")
		}
	}
	b.stands(card, clock, 3)
	if crashes != 1 || b.limitedRuns(card) != 1 {
		t.Fatalf("%d crashes, %d run_limited", crashes, b.limitedRuns(card))
	}
}

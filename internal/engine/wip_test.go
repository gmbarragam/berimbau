package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// waiting is an agent that holds its card running until $OUT/go exists.
const waiting = `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`

// release lets every waiting agent and slowCheck of b end, also when the test fails first.
func release(t testing.TB, b *bench) {
	t.Cleanup(func() {
		os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644)
		os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644)
	})
}

func runningCards(t *testing.T, b *bench, cards ...string) int {
	t.Helper()
	n := 0
	for _, id := range cards {
		if b.view(id).Card.Status == state.Running {
			n++
		}
	}
	return n
}

func TestOneCardRunsAtATimeWithoutAWorkspaceHook(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": waiting})
	release(t, b)
	first, second := b.newCard(""), b.newCard("")
	b.tick()
	b.tick()
	if n := runningCards(t, b, first.ID, second.ID); n != 1 {
		t.Fatalf("%d cards running, want 1", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(first.ID, "done", is(state.Done))
	b.until(second.ID, "done", is(state.Done))
}

func TestWIPLetsThatManyCardsRunAtOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	b.deps.Config.WIP = 2
	cards := []string{b.newCard("").ID, b.newCard("").ID, b.newCard("").ID}
	b.tick()
	b.tick()
	if n := runningCards(t, b, cards...); n != 2 {
		t.Fatalf("%d cards running, want wip = 2", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	for _, id := range cards {
		b.until(id, "done", is(state.Done))
	}
}

// slowPR is a board whose second step has an enter check before its agent.
const slowPR = "[[step]]\nid = \"plan\"\nagents = [{ name = \"wait\" }]\n" +
	"[[step]]\nid = \"pr\"\nenter = [{ check = \"slow\" }]\nagents = [{ name = \"wait\" }]\n"

// slowCheck blocks until $OUT/check exists. A test that needs a tick to reach its inline
// wait uses it and ends it from there: under load, a check that sleeps can end first.
const slowCheck = `while [ ! -f "$OUT/check" ]; do sleep 0.02; done`

// checking is a bench with wip 1 where card a is at pr, whose enter check runs after
// $OUT/check appears, and the newer card b is at plan. No tick waits for a check.
func checking(t *testing.T, check string) (b *bench, a, newer string) {
	t.Helper()
	b = newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": check})
	b.deps.Config.InlineWait = 0
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	a, newer = b.newCard("").ID, b.newCard("").ID
	b.moveToPR(a)
	return b, a, newer
}

func (b *bench) moveToPR(card string) {
	b.t.Helper()
	if _, err := engine.Open(b.deps).Move(ctx, card, "pr", ""); err != nil {
		b.t.Fatal(err)
	}
	b.take(card)
}

// checkExited waits until n check jobs of card have left exit.json.
func (b *bench) checkExited(card string, n int) {
	b.t.Helper()
	last, since := "", time.Now()
	for ; ; time.Sleep(10 * time.Millisecond) {
		exits, err := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", card, "jobs", "*", "*", contract.ExitFile))
		if err == nil && len(exits) == n {
			return
		}
		if s := b.stallState(card); s != last { // the supervisor starting is progress
			last, since = s, time.Now()
		} else if time.Since(since) > stallWindow {
			b.t.Fatalf("the check's exit.json (%d of %d) never came, and nothing changed for %v: %s", len(exits), n, stallWindow, last)
		}
	}
}

func (b *bench) wantStatus(card string, s state.Status) {
	b.t.Helper()
	if got := b.view(card).Card; got.Status != s {
		b.t.Fatalf("card %s is %s/%s, want %s", card, got.Status, got.Phase, s)
	}
}

func claimedAt(t *testing.T, v engine.View) time.Time {
	t.Helper()
	for _, r := range v.Records {
		if r.Kind == event.Claimed {
			return r.TS.WallClock()
		}
	}
	t.Fatalf("card was never claimed: %v", kinds(v))
	return time.Time{}
}

func TestAFinishedEnterCheckLaunchesBeforeANewerCard(t *testing.T) {
	t.Parallel()
	b, a, newer := checking(t, slowCheck)
	b.tick()
	b.wantStatus(a, state.Idle)
	b.wantStatus(newer, state.Idle)

	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(a, 1)
	b.tick()
	b.wantStatus(a, state.Running)
	b.wantStatus(newer, state.Idle)

	write(t, filepath.Join(b.out, "go"), "")
	b.until(a, "done", is(state.Done))
	b.until(newer, "done", is(state.Done))
	if first, second := claimedAt(t, b.view(a)), claimedAt(t, b.view(newer)); !first.Before(second) {
		t.Fatalf("the older card claimed at %s, the newer at %s", first, second)
	}
}

func TestAFailedEnterCheckFreesTheSlot(t *testing.T) {
	t.Parallel()
	b, a, newer := checking(t, slowCheck+"\nexit 1")
	b.tick()
	b.wantStatus(newer, state.Idle)

	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(a, 1)
	b.tick()
	if got := b.view(a).Card; got.Status != state.AwaitingHuman || got.Reason != "enter_check_fail" {
		t.Fatalf("the card with the failed check is %s (%s), want parked enter_check_fail", got.Status, got.Reason)
	}
	b.wantStatus(newer, state.Running)
}

// The check says 75 within the tick that started it, so the tick waits for it.
func TestAnEnterCheckSaying75FreesTheSlot(t *testing.T) {
	t.Parallel()
	b, a, newer := checking(t, `echo x >> "$OUT/runs"; exit 75`)
	b.deps.Config.InlineWait = 10 * time.Second
	b.tick()
	b.wantStatus(a, state.Idle)
	b.wantStatus(newer, state.Running)
	b.tick()
	if got := b.read("runs"); got != "x\n" {
		t.Fatalf("the check ran %q while the newer card held the slot, want once", got)
	}

	write(t, filepath.Join(b.out, "go"), "")
	b.until(newer, "done", is(state.Done))
	eventually(t, "the check to run again", func() bool { b.tick(); return len(b.read("runs")) > len("x\n") })
}

func TestA75ReadByALaterTickFreesTheSlot(t *testing.T) {
	t.Parallel()
	b, a, newer := checking(t, `echo x >> "$OUT/runs"; `+slowCheck+"\nexit 75")
	b.tick()
	b.wantStatus(newer, state.Idle)
	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(a, 1)
	b.tick()
	b.wantStatus(a, state.Idle)
	b.wantStatus(newer, state.Running)
	if got := b.read("runs"); got != "x\n" {
		t.Fatalf("the check ran %q, want once: the newer card has the slot", got)
	}
}

func TestA75EndingWhileALaterTickWaitsFreesTheSlot(t *testing.T) {
	t.Parallel()
	b, a, newer := checking(t, `echo x >> "$OUT/runs"; `+slowCheck+"\nexit 75")
	b.tick()
	b.deps.Config.InlineWait = 10 * time.Second
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644)
	}()
	b.tick()
	b.wantStatus(a, state.Idle)
	b.wantStatus(newer, state.Running)
	if got := b.read("runs"); got != "x\n" {
		t.Fatalf("the check ran %q, want once: the newer card has the slot", got)
	}
}

// saying75 is a bench with wip 1 and two cards at pr, a the older. Their enter check
// records its card in $OUT/runs, waits for $OUT/check and says 75. No tick waits for it.
func saying75(t *testing.T) (b *bench, a, newer string) {
	t.Helper()
	b = newBench(t, slowPR, map[string]string{"agents/wait": waiting,
		"checks/slow": `basename "$(dirname "$BERIMBAU_CARD")" >> "$OUT/runs"; ` + slowCheck + "\nexit 75"})
	b.deps.Config.InlineWait = 0
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	a, newer = b.newCard("").ID, b.newCard("").ID
	b.moveToPR(a)
	b.moveToPR(newer)
	return b, a, newer
}

// round75 ticks once and lets the check of card, which that tick should start, say 75.
func (b *bench) round75(card string) {
	b.t.Helper()
	gate := filepath.Join(b.out, "check")
	b.tick()
	write(b.t, gate, "")
	b.checkExited(card, 1)
	if err := os.Remove(gate); err != nil {
		b.t.Fatal(err)
	}
}

// rewriteExit changes the exit.json of card's only exited check job.
func (b *bench) rewriteExit(card string, change func(*contract.Exit)) {
	b.t.Helper()
	exits, err := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", card, "jobs", "*", "*", contract.ExitFile))
	if err != nil || len(exits) != 1 {
		b.t.Fatalf("exit.json files of %s: %v, %v; want one", card, exits, err)
	}
	dir := filepath.Dir(exits[0])
	e, err := contract.ReadExit(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	change(&e)
	if err := contract.WriteExit(dir, e); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) wantChecksRan(cards ...string) {
	b.t.Helper()
	want := strings.Join(cards, "\n") + "\n"
	if got := b.read("runs"); got != want {
		b.t.Fatalf("the checks ran for %q, want %q", got, want)
	}
}

// Of the cards whose check said 75, the one that has waited longest asks again.
func TestCardsSaying75TakeTurns(t *testing.T) {
	t.Parallel()
	b, a, newer := saying75(t)
	for _, card := range []string{a, newer, a, newer} {
		b.round75(card)
	}
	b.wantChecksRan(a, newer, a, newer)
}

// Each 75 is stamped an hour before the one that ended before it, as by a wall clock
// that steps back. The turns do not change.
func TestCardsSaying75TakeTurnsWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	b, a, newer := saying75(t)
	at := time.Now()
	for _, card := range []string{a, newer, a, newer} {
		b.round75(card)
		at = at.Add(-time.Hour)
		b.rewriteExit(card, func(e *contract.Exit) { e.EndedAt = stamp.Of(at) })
	}
	b.wantChecksRan(a, newer, a, newer)
}

// A 75 with no ended_mono, or one of another boot, ended before any of this boot's, so
// its card asks first; two such go by id.
func TestA75WithoutAStampOfThisBootAsksFirst(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		stamp func(*contract.Exit)
	}{
		{"no ended_mono", func(e *contract.Exit) { e.EndedMono = proc.Instant{} }},
		{"another boot", func(e *contract.Exit) { e.EndedMono.Boot = "an-earlier-boot" }},
	} {
		t.Run(tc.name+", the newer card", func(t *testing.T) {
			t.Parallel()
			b, a, newer := saying75(t)
			b.round75(a)
			b.round75(newer)
			b.rewriteExit(newer, tc.stamp)
			b.round75(newer)
			b.wantChecksRan(a, newer, newer)
		})
		t.Run(tc.name+", both cards", func(t *testing.T) {
			t.Parallel()
			b, a, newer := saying75(t)
			b.round75(a)
			b.round75(newer)
			b.rewriteExit(a, tc.stamp)
			b.rewriteExit(newer, tc.stamp)
			b.round75(a)
			b.wantChecksRan(a, newer, a)
		})
	}
}

func TestMoreCheckingCardsThanWIPGoOldestFirst(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n"+slowPR,
		map[string]string{"agents/wait": waiting, "checks/slow": slowCheck, "ws": "FAIL=\n" + wsHook})
	b.deps.Config.InlineWait, b.deps.Config.WIP = 0, 2
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	a, newer := b.newCard("").ID, b.newCard("").ID
	b.moveToPR(a)
	b.moveToPR(newer)
	b.tick()

	b.deps.Config.WIP = 1
	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(a, 1)
	b.checkExited(newer, 1)
	b.tick()
	b.wantStatus(a, state.Running)
	b.wantStatus(newer, state.Idle)
	b.checkExited(newer, 1)

	write(t, filepath.Join(b.out, "go"), "")
	b.until(a, "done", is(state.Done))
	b.until(newer, "done", is(state.Done))
}

func TestACardTakenElsewhereKeepsNoSlot(t *testing.T) {
	t.Parallel()
	b := newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": slowCheck})
	b.deps.Config.InlineWait = 0
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	elsewhere := b.checkout()
	a, newer := b.newCard("").ID, b.newCard("").ID
	b.moveToPR(a)
	b.tick()
	b.wantStatus(newer, state.Idle)

	if _, err := engine.Open(elsewhere).Take(ctx, a); err != nil {
		t.Fatal(err)
	}
	b.tick()
	b.wantStatus(newer, state.Running)
}

// TestARunInAnotherCheckoutTakesNoneOfThisOnesWIP: checkout A runs one card; B, with
// wip 1, still runs its own.
func TestARunInAnotherCheckoutTakesNoneOfThisOnesWIP(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": waiting})
	release(t, b)
	other := b.checkout()
	mine := b.newCard("")
	b.until(mine.ID, "a running agent", agentRunning)

	c, err := engine.Open(other).New(ctx, "theirs", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Take(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.view(c.ID).Card; !agentRunning(got) {
		t.Fatalf("checkout B's card is %s/%s while A runs another, want running", got.Status, got.Phase)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(mine.ID, "done", is(state.Done))
	for i := 0; i < 500 && b.view(c.ID).Card.Status != state.Done; i++ {
		if _, err := engine.Open(other).Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.view(c.ID).Card; got.Status != state.Done {
		t.Fatalf("checkout B's card is %s", got.Status)
	}
}

package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/state"
)

func TestRow14Reserved(t *testing.T) {
	reserved := func(x *in) { x.env.Reserved = true }
	full := func(x *in) { x.env.SlotsTaken, x.env.WIP = 1, 1 }
	routedAll := at(idleCard()).job(enterJob(1, 0), exited(exitWith(0))).job(whenJob(1, 0, 0), exited(exitWith(0)))
	cut := interruptedCard(run(runA, me), 1)
	cut.Attempts = 1
	decide(t, []row{
		{"no room", at(idleCard()).with(full), engine.NoRoom{Short: true}},
		{"no room, reserved too", at(idleCard()).with(full).with(reserved), engine.NoRoom{Short: true}},
		{"a check is held", at(idleCard()).with(reserved), engine.NoRoom{}},
		{"a launch is held", routedAll.with(reserved), engine.NoRoom{}},
		{"a failed result is still recorded", at(idleCard()).job(enterJob(1, 0), exited(exitWith(1))).with(reserved),
			engine.RecordCheck{Job: enterJob(1, 0), Result: result("pr-exists", 0, "fail", 1)}},
		{"a resume is not held", at(cut).with(reserved).with(full), engine.Launch{Slot: slot(2), Entry: 1, Agent: routed.Agents[1],
			Attempt: 2, ResumeOf: ptr(runA), Resume: "t1", Timeout: limits.Timeout}},
		{"too heavy comes first", at(idleCard()).with(reserved).with(func(x *in) { x.lim.Weight, x.env.WIP = 5, 4 }),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonTooHeavy,
				Detail: "step fix weighs 5, this machine holds 4 (wip in config.toml)"}},
	})
}

// oneByOne is an agent that holds its card running until $OUT/go-<card> or $OUT/go
// exists.
const oneByOne = `while [ ! -f "$OUT/go-$BERIMBAU_CARD_ID" ] && [ ! -f "$OUT/go" ]; do sleep 0.02; done`

// reserving is a weighted bench at wip 3 with steps w1 and w3, the given reserve_after
// and a fake clock. A test keeps its total advance under the step timeout of 48h, so no
// run is backstopped.
func reserving(t *testing.T, after *time.Duration) (*bench, *idstest.FakeClock) {
	t.Helper()
	b := newBench(t, "workspace = \".berimbau/ws\"\n[defaults]\ntimeout = \"48h\"\n"+
		"[[step]]\nid = \"w1\"\nweight = 1\nagents = [{ name = \"wait\" }]\n"+
		"[[step]]\nid = \"w3\"\nweight = 3\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": oneByOne, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	clk := idstest.NewFakeClock(time.Now())
	b.deps.Clock, b.deps.Config.WIP, b.deps.Config.ReserveAfter = clk, 3, after
	return b, clk
}

func wait(d time.Duration) *time.Duration { return &d }

// finish releases the agents of cards and ticks until they are done.
func (b *bench) finish(cards ...string) {
	b.t.Helper()
	for _, id := range cards {
		write(b.t, filepath.Join(b.out, "go-"+id), "")
	}
	for _, id := range cards {
		b.until(id, "done", is(state.Done))
	}
}

func (b *bench) want(statuses string, cards ...string) {
	b.t.Helper()
	if got := b.statuses(cards...); got != statuses {
		b.t.Fatalf("cards are %q, want %q", got, statuses)
	}
}

func (b *bench) waitingFile(card string) string {
	return filepath.Join(b.root, ".berimbau", "runs", card, "waiting-since")
}

// waitingSince is the content of card's waiting-since, "" when there is none.
func (b *bench) waitingSince(card string) string {
	data, err := os.ReadFile(b.waitingFile(card))
	if err != nil && !os.IsNotExist(err) {
		b.t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func stampText(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// reservation is the cards Overview marks as reserving, and since when.
func (b *bench) reservation() map[string]time.Time {
	b.t.Helper()
	o, err := b.engine().Overview(ctx, false)
	if err != nil {
		b.t.Fatal(err)
	}
	out := map[string]time.Time{}
	for _, v := range o.Cards {
		if v.ReservedSince != nil {
			out[v.Card.ID] = v.ReservedSince.WallClock()
		}
	}
	return out
}

func TestHeavyCardLaunchesAfterReserveAfter(t *testing.T) {
	t.Parallel()
	b, clk := reserving(t, wait(10*time.Minute))
	first := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	second := b.cardIn("w1")
	start := clk.Now()
	b.tick()
	b.want("running idle running", first, heavy, second)
	if got := b.waitingSince(heavy); got != stampText(start) {
		t.Fatalf("waiting-since = %q, want %q", got, stampText(start))
	}
	before := kinds(b.view(heavy))

	clk.Advance(9 * time.Minute)
	b.finish(first)
	third := b.cardIn("w1")
	b.tick()
	b.want("idle running running", heavy, second, third)
	if r := b.reservation(); len(r) != 0 {
		t.Fatalf("reservation before the deadline: %v", r)
	}

	clk.Advance(time.Minute)
	fourth := b.cardIn("w1")
	b.tick()
	b.want("idle running running idle", heavy, second, third, fourth)
	if r := b.reservation(); len(r) != 1 || !r[heavy].Equal(start.Add(10*time.Minute)) {
		t.Fatalf("reservation = %v, want %s since %s", r, heavy, start.Add(10*time.Minute))
	}
	if got := kinds(b.view(heavy)); len(got) != len(before) {
		t.Fatalf("waiting wrote events: %v then %v", before, got)
	}
	for _, k := range kinds(b.view(fourth)) {
		if k != event.CardCreated && k != event.Taken {
			t.Fatalf("a held card has the event %s", k)
		}
	}

	b.finish(second, third)
	b.tick()
	later := b.cardIn("w1")
	b.tick()
	b.want("running idle idle", heavy, fourth, later)
	if got := b.waitingSince(heavy); got != "" {
		t.Fatalf("waiting-since of the running card = %q", got)
	}
	b.finish(heavy, fourth, later)
}

func TestStrictFIFOHoldsNewerAtOnce(t *testing.T) {
	t.Parallel()
	b, _ := reserving(t, wait(0))
	older := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	newer := b.cardIn("w1")
	b.tick()
	b.want("running idle idle", older, heavy, newer)
	b.finish(older)
	b.tick()
	b.want("running idle", heavy, newer)
	b.finish(heavy, newer)
}

func TestOffIsPureBackfill(t *testing.T) {
	t.Parallel()
	b, clk := reserving(t, nil)
	first := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	b.tick()
	clk.Advance(24 * time.Hour)
	light := b.cardIn("w1")
	b.tick()
	b.want("idle running", heavy, light)
	if r := b.reservation(); len(r) != 0 {
		t.Fatalf("reservation with reserve_after off: %v", r)
	}
	b.finish(first, light, heavy)
}

func TestOnlyOneCardReserves(t *testing.T) {
	t.Parallel()
	b, clk := reserving(t, wait(10*time.Minute))
	light := b.cardIn("w1")
	b.tick()
	one, two := b.cardIn("w3"), b.cardIn("w3")
	start := clk.Now()
	b.tick()
	clk.Advance(10 * time.Minute)
	b.tick()
	if r := b.reservation(); len(r) != 1 || r[one].IsZero() {
		t.Fatalf("reservation = %v, want only %s", r, one)
	}
	b.finish(light)
	b.tick()
	b.want("running idle", one, two)
	if got := b.waitingSince(two); got != stampText(start) {
		t.Fatalf("waiting-since of the second = %q, want %q", got, stampText(start))
	}
	if r := b.reservation(); len(r) != 1 || !r[two].Equal(start.Add(10*time.Minute)) {
		t.Fatalf("reservation = %v, want %s", r, two)
	}
	b.finish(one, two)
}

func TestOlderCardIsNotHeld(t *testing.T) {
	t.Parallel()
	b, _ := reserving(t, wait(0))
	older := b.cardIn("w1")
	if _, err := b.engine().Stop(ctx, older, ""); err != nil {
		t.Fatal(err)
	}
	running := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	b.tick()
	if _, err := b.engine().Move(ctx, older, "w1", ""); err != nil {
		t.Fatal(err)
	}
	b.take(older)
	b.tick()
	b.want("running running idle", older, running, heavy)
	b.finish(older, running, heavy)
}

// behind75 is a weighted bench at wip 3 with steps w1 and w3, and g1 and g3 of the same
// weights behind an enter check that says 75 until $OUT/ready exists.
func behind75(t *testing.T, after *time.Duration) (*bench, *idstest.FakeClock) {
	t.Helper()
	step := func(id, more string) string {
		return "[[step]]\nid = \"" + id + "\"\nagents = [{ name = \"wait\" }]\n" + more
	}
	const gate = "enter = [{ check = \"gate\" }]\n"
	b := newBench(t, "workspace = \".berimbau/ws\"\n[defaults]\ntimeout = \"48h\"\n"+
		step("w1", "")+step("w3", "weight = 3\n")+step("g1", gate)+step("g3", "weight = 3\n"+gate),
		map[string]string{"agents/wait": oneByOne, "checks/gate": `[ -f "$OUT/ready" ] || exit 75`, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	clk := idstest.NewFakeClock(time.Now())
	b.deps.Clock, b.deps.Config.WIP, b.deps.Config.ReserveAfter = clk, 3, after
	return b, clk
}

// A card about to ask a 75 again holds newer cards back first: they would otherwise
// take the room before its turn in the second pass, every time it came free.
func TestReserverAskingA75AgainKeepsItsRoom(t *testing.T) {
	t.Parallel()
	b, clk := behind75(t, wait(10*time.Minute))
	heavy := b.cardIn("g3")
	b.tick() // its check says 75
	light := b.cardIn("w1")
	b.tick()
	b.want("idle running", heavy, light)
	clk.Advance(10 * time.Minute)
	queued := b.cardIn("w1")
	write(t, filepath.Join(b.out, "ready"), "")
	b.finish(light)
	b.tick()
	b.want("running idle", heavy, queued)
	b.finish(heavy, queued)
}

func TestOlderCardAsksA75AgainPastANewerReserver(t *testing.T) {
	t.Parallel()
	b, _ := behind75(t, wait(0))
	older := b.cardIn("g1")
	b.tick() // its check says 75
	running := b.cardIn("w1")
	heavy := b.cardIn("w3")
	write(t, filepath.Join(b.out, "ready"), "")
	b.tick()
	b.want("running running idle", older, running, heavy)
	b.finish(older, running, heavy)
}

// The older card is short only in the second pass, after a newer one became the
// reserver. It takes over, so a card between the two is held too.
func TestOlderCardTakesOverTheReservation(t *testing.T) {
	t.Parallel()
	b, _ := behind75(t, wait(0))
	older := b.cardIn("g3")
	middle := b.cardIn("g1")
	b.tick() // both checks say 75, the older one's first
	light := b.cardIn("w1")
	heavy := b.cardIn("w3")
	write(t, filepath.Join(b.out, "ready"), "")
	b.tick()
	b.want("idle idle running idle", older, middle, light, heavy)
	b.finish(light, older, middle, heavy)
}

func TestCheckingCardPassesTheReservation(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n"+
		"[[step]]\nid = \"w1\"\nagents = [{ name = \"wait\" }]\n"+
		"[[step]]\nid = \"w3\"\nweight = 3\nagents = [{ name = \"wait\" }]\n"+
		"[[step]]\nid = \"pr\"\nenter = [{ check = \"slow\" }, { check = \"second\" }]\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": oneByOne, "checks/slow": slowCheck, "checks/second": "true", "ws": "FAIL=\n" + wsHook})
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	clk := idstest.NewFakeClock(time.Now())
	b.deps.Clock, b.deps.Config.WIP, b.deps.Config.ReserveAfter, b.deps.Config.InlineWait = clk, 3, wait(10*time.Minute), 0
	light := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	checker := b.cardIn("pr")
	b.tick()
	b.want("running idle idle", light, heavy, checker)

	clk.Advance(10 * time.Minute)
	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(checker, 1)
	// The second check and the agent both start with the heavy card reserving.
	b.until(checker, "a running agent", agentRunning)
	b.want("idle", heavy)
	b.finish(light, checker)
	b.until(heavy, "a running agent", agentRunning)
	b.finish(heavy)
}

func TestWaitingClearedWhenNoLongerWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		leave func(b *bench, light, heavy string)
	}{
		{"launched", func(b *bench, light, _ string) { b.finish(light) }},
		{"stopped", func(b *bench, _, heavy string) {
			if _, err := b.engine().Stop(ctx, heavy, ""); err != nil {
				b.t.Fatal(err)
			}
		}},
		{"cancelled", func(b *bench, _, heavy string) {
			if _, err := b.engine().Cancel(ctx, heavy, ""); err != nil {
				b.t.Fatal(err)
			}
		}},
		{"moved to a light step", func(b *bench, _, heavy string) {
			if _, err := b.engine().Move(ctx, heavy, "w1", ""); err != nil {
				b.t.Fatal(err)
			}
			b.take(heavy)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, _ := reserving(t, wait(0))
			light := b.cardIn("w1")
			b.tick()
			heavy := b.cardIn("w3")
			b.tick()
			if b.waitingSince(heavy) == "" {
				t.Fatal("the heavy card is not waiting")
			}
			tc.leave(b, light, heavy)
			b.tick()
			if got := b.waitingSince(heavy); got != "" {
				t.Fatalf("waiting-since = %q, want none", got)
			}
			if tc.name != "launched" {
				newer := b.cardIn("w1")
				b.tick()
				b.want("running", newer)
			}
			write(t, filepath.Join(b.out, "go"), "")
		})
	}
}

func TestWaitingSinceSurvivesRestartAndBadFile(t *testing.T) {
	t.Parallel()
	b, clk := reserving(t, wait(10*time.Minute))
	light := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	start := clk.Now()
	b.tick()
	clk.Advance(time.Minute)
	b.tick() // every tick of the bench is a new engine
	if got := b.waitingSince(heavy); got != stampText(start) {
		t.Fatalf("waiting-since = %q, want the first %q", got, stampText(start))
	}
	for _, bad := range []string{"", "yesterday", stampText(clk.Now().Add(time.Hour))} {
		write(t, b.waitingFile(heavy), bad)
		clk.Advance(time.Second)
		b.tick()
		if got := b.waitingSince(heavy); got != stampText(clk.Now()) {
			t.Fatalf("over %q: waiting-since = %q, want %q", bad, got, stampText(clk.Now()))
		}
	}
	b.finish(light, heavy)
}

// TestUnwritableWaitingFileStopsOnlyItsCard: the failure is that card's error, it
// reserves nothing, and the others go on.
func TestUnwritableWaitingFileStopsOnlyItsCard(t *testing.T) {
	t.Parallel()
	b, _ := reserving(t, wait(0))
	light := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	newer := b.cardIn("w1")
	write(t, filepath.Join(b.waitingFile(heavy), "in the way"), "")
	res, err := b.engine().Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, c := range res.Cards {
		if c.Err != nil {
			failed = append(failed, c.Card)
		}
	}
	if len(failed) != 1 || failed[0] != heavy {
		t.Fatalf("cards with errors: %v, want %s", failed, heavy)
	}
	b.want("idle running", heavy, newer)
	if err := os.RemoveAll(b.waitingFile(heavy)); err != nil {
		t.Fatal(err)
	}
	b.finish(light, newer, heavy)
}

func TestTooHeavyNeverReserves(t *testing.T) {
	t.Parallel()
	b, _ := reserving(t, wait(0))
	b.deps.Config.WIP = 2
	heavy := b.cardIn("w3")
	light := b.cardIn("w1")
	b.tick()
	b.want("awaiting_human running", heavy, light)
	if got := b.waitingSince(heavy); got != "" {
		t.Fatalf("a card that can never fit waits since %q", got)
	}
	b.finish(light)
}

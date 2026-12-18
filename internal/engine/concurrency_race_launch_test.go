package engine_test

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// A person's stop in checkout B lands while checkout A's tick launches. B read the card
// before A's claim, minted its event, and appended it after A's refold: A's next tick
// kills the agent, and a take then runs the card again.
func TestStopFromAnotherCheckoutKillsTheLateLaunch(t *testing.T) {
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n",
		map[string]string{"agents/sleeper": `echo $$ >> "$OUT/pids"; echo run >> "$OUT/invocations"; exec sleep 25.77`})
	other := b.checkout()
	card := b.newCard("x").ID

	var acts []string
	_, err := engine.Change(ctx, engine.Open(other), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		// exactly what Engine.Stop builds for a card with no active run
		ev := l.NewEvent(c.ID, c.Head, event.Stopped, c.Step, nil, event.StoppedData{}, nil)
		for _, ct := range b.tick().Cards { // checkout A's tick runs between B's read and B's write
			acts = append(acts, ct.Acts...)
		}
		return ev, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("A's tick while B's stop was in flight: %q", acts)
	b.waitFor("pids")
	v := b.view(card)
	t.Logf("after the stop landed: status=%s phase=%s active=%v open=%d warnings=%q", v.Card.Status, v.Card.Phase, v.Card.Active != nil, len(v.Card.Open), v.Card.Warnings)
	for i := 0; i < 3; i++ {
		for _, ct := range b.tick().Cards {
			t.Logf("A tick %d: %q hold=%v", i, ct.Acts, ct.Hold)
		}
	}
	ghost := pidAlive(t, b, "pids")
	t.Logf("agent process alive, known to no fold: %v", ghost)
	if ghost {
		t.Errorf("a launched agent ran with no run in the card's fold and was not killed")
	}

	// The person takes the card again to resume it.
	b.take(card)
	for i := 0; i < 5; i++ {
		for _, ct := range b.tick().Cards {
			t.Logf("after take, A tick %d: %q", i, ct.Acts)
		}
		time.Sleep(50 * time.Millisecond)
	}
	v = b.view(card)
	t.Logf("after take + 5 ticks: status=%s phase=%s active=%v launches=%d invocations=%q", v.Card.Status, v.Card.Phase, v.Card.Active != nil, v.Card.Launches, strings.Fields(b.read("invocations")))

	if v.Card.Active == nil {
		t.Errorf("the card (status %s) launched nothing after take", v.Card.Status)
	}
	if _, err := b.engine().Cancel(ctx, card, "done"); err != nil {
		t.Fatal(err)
	}
	b.until(card, "closed", func(c state.Card) bool { return len(c.Open) == 0 })
}

func (b *bench) nothingLeftInQuiet(root string) {
	filepath.WalkDir(filepath.Join(root, ".berimbau", "runs"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == contract.ProcFile {
			if p, err := contract.ReadProc(filepath.Dir(path)); err == nil {
				syscall.Kill(p.Supervisor.PID, syscall.SIGTERM)
			}
		}
		return nil
	})
}

// The same interleaving with `move` (what Engine.Move builds): the launched run is in no
// fold, so a tick kills it before it launches another beside it.
func TestMoveFromAnotherCheckoutLeavesOneAgent(t *testing.T) {
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n",
		map[string]string{"agents/sleeper": `echo $$ >> "$OUT/pids"; exec sleep 25.77`})
	other := b.checkout()
	card := b.newCard("x").ID
	_, err := engine.Change(ctx, engine.Open(other), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		ev := l.NewEvent(c.ID, c.Head, event.Moved, "work", nil, event.MovedData{From: c.Step, To: "work"}, nil)
		b.tick()
		return ev, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b.waitFor("pids")
	v := b.view(card)
	t.Logf("after the move landed: status=%s open=%d warnings=%q", v.Card.Status, len(v.Card.Open), v.Card.Warnings)
	b.take(card) // consent is per card; harmless if already held
	for i := 0; i < 3; i++ {
		for _, ct := range b.tick().Cards {
			t.Logf("A tick %d: %q", i, ct.Acts)
		}
	}
	eventually(t, "second pid", func() bool { return len(strings.Fields(b.read("pids"))) >= 2 })
	alive := 0
	for _, f := range strings.Fields(b.read("pids")) {
		var pid int
		fmt.Sscan(f, &pid)
		if _, ok := sys.Token(pid); ok {
			alive++
		}
	}
	v = b.view(card)
	t.Logf("pids=%q alive=%d; fold: open runs=%d", strings.Fields(b.read("pids")), alive, len(v.Card.Open))
	b.nothingLeftInQuiet(b.root)
	if alive > 1 {
		t.Errorf("%d agents of one card are alive at once in one checkout; the fold knows %d run(s)", alive, len(v.Card.Open))
	}
}

// A person's stop from checkout B, read before and written after the one tick of
// checkout A that records the run's end and enters the next step: the card stays stopped.
func TestStopRacingAnAdvanceKeepsTheCardStopped(t *testing.T) {
	b := newBench(t, "[[step]]\nid = \"build\"\nagents = [{ name = \"quick\" }]\nnext = \"ship\"\n\n[[step]]\nid = \"ship\"\nagents = [{ name = \"sleeper\" }]\n",
		map[string]string{"agents/quick": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done; touch "$OUT/built"`, "agents/sleeper": `echo $$ >> "$OUT/pids"; exec sleep 25.77`})
	other := b.checkout()
	card := b.newCard("x").ID
	b.until(card, "a running agent", agentRunning)
	var acts []string
	after, err := engine.Change(ctx, engine.Open(other), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		run := c.Active.ID // what Engine.Stop builds
		ev := l.NewEvent(c.ID, c.Head, event.Stopped, c.Step, &run, event.StoppedData{Run: &run}, nil)
		write(t, filepath.Join(b.out, "go"), "") // the build agent finishes now
		b.waitFor("built")
		time.Sleep(300 * time.Millisecond) // its supervisor writes exit.json
		for _, ct := range b.tick().Cards {
			acts = append(acts, ct.Acts...)
		}
		return ev, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("A's one tick while B's stop was in flight: %q", acts)
	t.Logf("what B's stop command got back: step=%s status=%s", after.Step, after.Status)
	b.waitFor("pids")
	v := b.view(card)
	t.Logf("the card now: step=%s status=%s phase=%s; ship's agent alive=%v; warnings=%q", v.Card.Step, v.Card.Status, v.Card.Phase, pidAlive(t, b, "pids"), v.Card.Warnings)
	stopped := v.Card.Status == state.Stopped
	if _, err := b.engine().Cancel(ctx, card, "probe over"); err != nil {
		t.Fatal(err)
	}
	b.until(card, "closed", func(c state.Card) bool { return len(c.Open) == 0 })
	if !stopped {
		t.Errorf("the stop was appended and the card runs the next step")
	}
}

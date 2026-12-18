package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const fifoBoard = "[[step]]\nid = \"work\"\nagents = [{ name = \"fifo\" }]\n"

// tickWithin runs one tick and fails when it does not return in time: a read of a
// poisoned run directory must never hold the locks.
func (b *bench) tickWithin(d time.Duration) engine.TickResult {
	b.t.Helper()
	type out struct {
		res engine.TickResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := b.engine().Tick(ctx)
		done <- out{res, err}
	}()
	select {
	case o := <-done:
		if o.err != nil {
			b.t.Fatal(o.err)
		}
		return o.res
	case <-time.After(d):
		b.t.Fatalf("tick did not return within %v", d)
	}
	return engine.TickResult{}
}

func cardErr(res engine.TickResult, card string) error {
	for _, c := range res.Cards {
		if c.Card == card {
			return c.Err
		}
	}
	return nil
}

func (b *bench) runDirOf(c state.Card) string {
	return filepath.Join(b.root, ".berimbau", "runs", c.ID, c.Active.ID)
}

func parkedRecords(t *testing.T, b *bench, card string) []event.ParkedData {
	t.Helper()
	return dataOf[event.ParkedData](t, b.view(card), event.Parked)
}

// settleParked ticks, bounded, until the card is parked.
func (b *bench) settleParked(card string) state.Card {
	b.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b.tickWithin(10 * time.Second)
		if c := b.view(card).Card; c.Status == state.AwaitingHuman {
			return c
		}
	}
	b.t.Fatalf("card never parked: %+v", b.view(card).Card)
	return state.Card{}
}

func (b *bench) wantRefused(c state.Card, file string) {
	b.t.Helper()
	if c.Reason != engine.ReasonRunFileRefused || !strings.Contains(c.Detail, file) {
		b.t.Fatalf("card parked %q %q, want %s naming %s", c.Reason, c.Detail, engine.ReasonRunFileRefused, file)
	}
	before := len(parkedRecords(b.t, b, c.ID))
	b.tickWithin(10 * time.Second)
	if n := len(parkedRecords(b.t, b, c.ID)); n != before {
		b.t.Fatalf("a second tick parked again: %d parked events, was %d", n, before)
	}
}

func TestCardParksWhenAgentLeavesFifoMeta(t *testing.T) {
	t.Parallel()
	b := newBench(t, fifoBoard, map[string]string{"agents/fifo": `mkfifo "$BERIMBAU_RUN_DIR/meta.json"`})
	c := b.newCard("")
	b.wantRefused(b.settleParked(c.ID), "meta.json")
}

func TestFifoExitJsonParksTheCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, fifoBoard, map[string]string{"agents/fifo": `echo ready > "$OUT/ready"; exec sleep 30`})
	c := b.newCard("")
	c = b.until(c.ID, "a running agent", agentRunning)
	b.waitFor("ready")
	poison(t, filepath.Join(b.runDirOf(c), contract.ExitFile))
	b.wantRefused(b.settleParked(c.ID), "exit.json")
	b.endRun(c)
}

func TestFifoProcJsonParksTheCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, fifoBoard, map[string]string{"agents/fifo": `echo ready > "$OUT/ready"; exec sleep 30`})
	c := b.newCard("")
	c = b.until(c.ID, "a running agent", agentRunning)
	b.waitFor("ready")
	poison(t, filepath.Join(b.runDirOf(c), contract.ProcFile))
	b.wantRefused(b.settleParked(c.ID), "proc.json")
	b.endRun(c)
}

// endRun kills the sleeper the test left running, once the poisoned file is gone.
func (b *bench) endRun(c state.Card) {
	b.t.Helper()
	r := c.Active
	os.Remove(filepath.Join(b.runDirOf(c), contract.ProcFile))
	syscall.Kill(-r.Started.PGID, syscall.SIGKILL)
	syscall.Kill(r.Started.Supervisor.PID, syscall.SIGKILL)
	eventually(b.t, "the agent group to be gone", func() bool { return !sys.GroupAlive(r.Started.PGID) })
}

func TestFifoFeedbackFileFallsBackToEventText(t *testing.T) {
	t.Parallel()
	runs := t.TempDir()
	f := state.Feedback{From: "evt1", Text: "from the event"}
	path := filepath.Join(runs, "card1", "feedback", "evt1.txt")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan []byte, 1)
	go func() { done <- engine.FeedbackText(runs, "card1", f) }()
	select {
	case got := <-done:
		if string(got) != "from the event" {
			t.Fatalf("feedback = %q, want the event's text", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("feedback blocked on a FIFO")
	}
}

func TestFifoJobLogIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "stdout.log")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := engine.ReadLog(path); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, contract.ErrNotRegular) {
			t.Fatalf("readLog = %v, want ErrNotRegular", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readLog blocked on a FIFO")
	}
}

func poison(t *testing.T, path string) {
	t.Helper()
	os.Remove(path)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTickReturnsAfterStopAndCancelWithPoisonedRunDir(t *testing.T) {
	t.Parallel()
	for _, cmd := range []string{"stop", "cancel"} {
		t.Run(cmd, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, fifoBoard, map[string]string{"agents/fifo": `mkfifo "$BERIMBAU_RUN_DIR/meta.json"; echo ready > "$OUT/ready"; exec sleep 30`})
			c := b.newCard("")
			c = b.until(c.ID, "a running agent", agentRunning)
			b.waitFor("ready")
			var err error
			if cmd == "stop" {
				_, err = b.engine().Stop(ctx, c.ID, "")
			} else {
				_, err = b.engine().Cancel(ctx, c.ID, "")
			}
			if err != nil {
				t.Fatal(err)
			}
			res := b.tickWithin(10 * time.Second)
			if err := cardErr(res, c.ID); !errors.Is(err, contract.ErrNotRegular) || !strings.Contains(err.Error(), "meta.json") {
				t.Fatalf("tick after %s reported %v, want an error naming meta.json", cmd, err)
			}
			b.tickWithin(10 * time.Second)
		})
	}
}

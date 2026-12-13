package engine_test

import (
	"path/filepath"
	"syscall"
	"testing"

	"berimbau/internal/state"
)

// A held card keeps its WIP slot while its agent lives, also one whose supervisor died,
// and gives it up when the agent ends, though nothing records the end.
func TestNewerCardKeepsItsSlotOnlyWhileItsAgentLives(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": waiting})
	release(t, b)
	held := b.newCard("")
	running := b.until(held.ID, "an agent", func(c state.Card) bool {
		return agentRunning(c) && c.Active != nil && c.Active.Started != nil
	})
	b.fromTheFuture(held.ID)
	other := b.newCard("")

	wantBlocked := func(when string) {
		t.Helper()
		b.tick()
		if c := b.view(other.ID).Card; c.Status != state.Idle {
			t.Errorf("%s: the other card is %s, want idle", when, c.Status)
		}
		o, err := b.engine().Overview(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if o.Used != 1 {
			t.Errorf("%s: status counts %d used, want 1", when, o.Used)
		}
	}
	wantBlocked("supervisor alive")
	// The supervisor is this test's own child, by the pid run_started recorded.
	if err := syscall.Kill(running.Active.Started.Supervisor.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	wantBlocked("supervisor dead, agent alive")

	before := b.cardPages(held.ID)
	write(t, filepath.Join(b.out, "go"), "")
	b.until(other.ID, "done", is(state.Done))
	o, err := b.engine().Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if o.Used != 0 {
		t.Errorf("status counts %d used after both agents ended, want 0", o.Used)
	}
	if n := b.cardPages(held.ID); n != before {
		t.Errorf("the held card went from %d pages to %d", before, n)
	}
}

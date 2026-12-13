package engine_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"berimbau/internal/engine"
)

// TestReleasedCalledWithTheLockFree: a command that writes calls Released once the project
// lock is free. A watch woken by the command's event, while the lock was still held, was
// turned away and used that wake up; this is the one it acts on.
func TestReleasedCalledWithTheLockFree(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"do\"\nagents = [{ name = \"doer\" }]\n", map[string]string{"agents/doer": "exit 0"})
	path := filepath.Join(b.root, ".berimbau", "runs", ".lock")
	var free []bool
	b.deps.Released = func() {
		f, err := os.OpenFile(path, os.O_RDWR, 0o644)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close() // closing drops the flock
		free = append(free, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil)
	}
	e := engine.Open(b.deps)
	c, err := e.New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	if len(free) != 2 || !free[0] || !free[1] {
		t.Errorf("lock free at each call: %v, want [true true]: once for new, once for stop", free)
	}
	// A tick must not call it: a watch would wake itself forever.
	if _, err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(free) != 2 {
		t.Errorf("%d calls after a tick, want 2", len(free))
	}
}

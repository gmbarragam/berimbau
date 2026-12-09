package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/state"
)

func TestTickWithMachineErrLaunchesNothing(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 1, 1)
	c := b.newCard("")
	before := len(b.view(c.ID).Records)
	cause := errors.New("x")
	b.deps.Machine.Err = cause
	_, err := b.engine().Tick(ctx)
	if !errors.Is(err, cause) {
		t.Fatalf("Tick = %v, want an error wrapping %v", err, cause)
	}
	if n := len(b.view(c.ID).Records); n != before {
		t.Fatalf("%d events, was %d", n, before)
	}
	if _, err := os.Stat(b.deps.Machine.LockPath); err == nil {
		t.Fatal("the machine lock file was created")
	}
	if st := b.view(c.ID).Card.Status; st != state.Idle {
		t.Fatalf("card %s, want idle", st)
	}
}

func TestTickWithoutMachineErrUnchanged(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 1, 1)
	c := b.newCard("")
	b.tick()
	if st := b.view(c.ID).Card.Status; st != state.Running {
		t.Fatalf("card %s, want running", st)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "done", is(state.Done))
}

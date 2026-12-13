package machine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"berimbau/internal/machine"
	"berimbau/internal/store"
	_ "berimbau/internal/testenv"
)

func stateHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	return dir
}

func TestStateDirFollowsXDG(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/x")
	if got, _ := machine.StateDir(); got != "/x/berimbau" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("HOME", "/h")
	if got, _ := machine.StateDir(); got != "/h/.local/state/berimbau" {
		t.Fatalf("got %q", got)
	}
}

func TestWakeCreatesAndChanges(t *testing.T) {
	stateHome(t)
	if s := machine.WakeStamp(); s != 0 {
		t.Fatalf("stamp before any wake = %d", s)
	}
	if err := machine.Wake(); err != nil {
		t.Fatal(err)
	}
	first := machine.WakeStamp()
	if first <= 0 {
		t.Fatalf("stamp after wake = %d", first)
	}
	time.Sleep(10 * time.Millisecond)
	if err := machine.Wake(); err != nil {
		t.Fatal(err)
	}
	// != as serve and the watch compare it: the mtime is wall clock from two sources (the
	// filesystem on create, Go on touch), which can differ by seconds, so it is never ordered.
	if second := machine.WakeStamp(); second == first {
		t.Fatalf("the stamp did not change after a second wake: %d", second)
	}
}

func TestWakeCreatesTheDirectory(t *testing.T) {
	dir := stateHome(t)
	if _, err := os.Stat(filepath.Join(dir, "berimbau")); err == nil {
		t.Fatal("the state dir exists before the wake")
	}
	if err := machine.Wake(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "berimbau", "wake")); err != nil {
		t.Fatal(err)
	}
}

func TestSleepReturnsOnWake(t *testing.T) {
	stateHome(t)
	seen := machine.WakeStamp()
	go func() {
		time.Sleep(100 * time.Millisecond)
		machine.Wake()
	}()
	start := time.Now()
	machine.Sleep(context.Background(), 5*time.Second, seen)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("slept %s after a wake", d)
	}
}

func TestSleepReturnsOnContext(t *testing.T) {
	stateHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	machine.Sleep(ctx, 5*time.Second, machine.WakeStamp())
	if d := time.Since(start); d > time.Second {
		t.Fatalf("slept %s on a done context", d)
	}
}

func TestSleepWaitsTheInterval(t *testing.T) {
	stateHome(t)
	start := time.Now()
	machine.Sleep(context.Background(), 300*time.Millisecond, machine.WakeStamp())
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Fatalf("slept only %s", d)
	}
}

func TestSleepSeesAWakeBeforeItStarted(t *testing.T) {
	stateHome(t)
	seen := machine.WakeStamp()
	if err := machine.Wake(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	machine.Sleep(context.Background(), 5*time.Second, seen)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("slept %s though a write came during the pass", d)
	}
}

type fakePages struct {
	store.Pages
	err error
}

func (f fakePages) Create(context.Context, store.NewPage) error { return f.err }

func TestWakingTouchesAfterCreate(t *testing.T) {
	stateHome(t)
	failing := machine.Waking{Pages: fakePages{err: store.ErrExists}}
	if err := failing.Create(context.Background(), store.NewPage{}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("err = %v", err)
	}
	if s := machine.WakeStamp(); s != 0 {
		t.Fatalf("a failed create touched the wake: %d", s)
	}
	if err := (machine.Waking{Pages: fakePages{}}).Create(context.Background(), store.NewPage{}); err != nil {
		t.Fatal(err)
	}
	if s := machine.WakeStamp(); s == 0 {
		t.Fatal("a create did not touch the wake")
	}
}

func TestWakingIgnoresATouchFailure(t *testing.T) {
	dir := stateHome(t)
	// The state dir "berimbau" is a file, so the wake cannot be made.
	if err := os.WriteFile(filepath.Join(dir, "berimbau"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (machine.Waking{Pages: fakePages{}}).Create(context.Background(), store.NewPage{}); err != nil {
		t.Fatalf("a failed touch failed the create: %v", err)
	}
}

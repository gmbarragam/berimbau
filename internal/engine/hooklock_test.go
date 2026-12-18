package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

// hookBound is how long a test waits for something that must happen at once, or for a
// hook to start. A hook that never starts is a failure, not a hang.
const hookBound = 10 * time.Second

// gatedHook is a workspace hook whose prepare touches $OUT/started, appends the card to
// $OUT/starts and waits for $OUT/release (a hook of FAIL=prepare then exits 1).
const gatedHook = `
case $1 in
prepare)
  echo "$2" >> "$OUT/starts"; touch "$OUT/started"
  while [ ! -f "$OUT/release" ]; do sleep 0.02; done
  [ "$FAIL" = prepare ] && { echo "hook broke" >&2; exit 1; }
  mkdir -p "$OUT/ws/$2"; echo "$OUT/ws/$2" ;;
release) echo "$2" >> "$OUT/releases"; touch "$OUT/started"
  while [ ! -f "$OUT/release" ]; do sleep 0.02; done
  rm -rf "$OUT/ws/$2" ;;
esac`

func gatedBench(t *testing.T, fail string) *bench {
	t.Helper()
	b := newBench(t, wsBoard, map[string]string{
		"ws":          "FAIL=" + fail + "\n" + gatedHook,
		"agents/work": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`,
		"checks/look": "true",
		"checks/made": "true",
	})
	b.deps.LockWait = time.Second
	b.deps.Machine = &engine.Machine{WIP: 2, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return 0, nil }}
	t.Cleanup(func() {
		os.WriteFile(filepath.Join(b.out, "release"), nil, 0o644)
		os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644)
	})
	return b
}

type tickOut struct {
	res engine.TickResult
	err error
}

// tickInBackground starts a tick and returns what it will say; the hook is not released.
func (b *bench) tickInBackground() <-chan tickOut {
	ch := make(chan tickOut, 1)
	e := b.engine()
	go func() {
		res, err := e.Tick(ctx)
		ch <- tickOut{res, err}
	}()
	return ch
}

func (b *bench) hookStarted() {
	b.t.Helper()
	for end := time.Now().Add(hookBound); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(b.out, "started")); err == nil {
			return
		}
		if time.Now().After(end) {
			b.t.Fatal("the hook never started")
		}
	}
}

func (b *bench) releaseHook() { write(b.t, filepath.Join(b.out, "release"), "") }

func (b *bench) endHook(ch <-chan tickOut) tickOut {
	b.t.Helper()
	b.releaseHook()
	select {
	case o := <-ch:
		if o.err != nil {
			b.t.Fatal(o.err)
		}
		return o
	case <-time.After(hookBound):
		b.t.Fatal("the tick did not end after its hook was released")
		return tickOut{}
	}
}

// tryLock takes the flock at path without waiting; ok is false when it is held.
func tryLock(t *testing.T, path string) (unlock func(), ok bool) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, false
	}
	unlock = func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }
	t.Cleanup(unlock)
	return unlock, true
}

func (b *bench) lines(name string) int {
	return len(strings.Fields(b.read(name)))
}

func TestWorkspaceHookRunsWithoutTheProjectLock(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	unlock, ok := tryLock(t, filepath.Join(b.root, ".berimbau", "runs", ".lock"))
	if !ok {
		b.endHook(ch)
		t.Fatal("the project lock is held while the hook runs")
	}
	unlock()
	if _, err := engine.Open(b.deps).New(ctx, "added meanwhile", ""); err != nil {
		t.Errorf("add during a hook: %v", err)
	}
	if _, err := engine.Open(b.deps).Status(ctx); err != nil {
		t.Errorf("status during a hook: %v", err)
	}
	b.endHook(ch)
}

func TestWorkspaceHookRunsWithoutTheMachineLock(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	unlock, ok := tryLock(t, b.deps.Machine.LockPath)
	if !ok {
		b.endHook(ch)
		t.Fatal("the machine lock is held while the hook runs")
	}
	unlock()
	b.endHook(ch)
}

func TestTwoTicksNeverRunTheSameHookTwice(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	second := b.tickInBackground()
	var res engine.TickResult
	select {
	case o := <-second:
		if res = o.res; o.err != nil || res.Busy {
			b.endHook(ch)
			t.Fatalf("the second tick: busy %v, %v; want it to run", res.Busy, o.err)
		}
	case <-time.After(hookBound):
		// It is in a second hook of its own: the card's lock did not keep it out.
		b.releaseHook()
		t.Fatalf("the second tick is stuck in the hook: the card's workspace.lock did not skip it (hook starts: %d)", b.lines("starts"))
	}
	for _, cr := range res.Cards {
		if cr.Err != nil || len(cr.Warnings) > 0 {
			t.Errorf("the second tick failed or warned for %s: %v %v", cr.Card, cr.Err, cr.Warnings)
		}
	}
	if n := b.lines("starts"); n != 1 {
		t.Fatalf("the hook started %d times during one hook run, want once", n)
	}
	b.endHook(ch)
	b.until(c.ID, "a running agent", agentRunning)
	if n := b.lines("starts"); n != 1 {
		t.Fatalf("the hook started %d times, want once", n)
	}
}

func TestTickEndsBusyWhenALockIsTakenDuringAHook(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	before := len(kinds(b.view(c.ID)))
	ch := b.tickInBackground()
	b.hookStarted()
	if _, ok := tryLock(t, filepath.Join(b.root, ".berimbau", "runs", ".lock")); !ok {
		b.endHook(ch)
		t.Fatal("the project lock is held while the hook runs")
	}
	out := b.endHook(ch)
	if !out.res.Busy {
		t.Errorf("the tick that lost its lock is not Busy: %+v", out.res)
	}
	if _, err := os.Stat(recordedWorkspace(b, c.ID)); err == nil {
		t.Error("a workspace was recorded after the lock was lost")
	}
	if got := len(kinds(b.view(c.ID))); got != before {
		t.Errorf("the card got %d new events after the lock was lost", got-before)
	}
}

func TestCardStoppedDuringAHookIsNotLaunched(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	if _, err := engine.Open(b.deps).Stop(ctx, c.ID, "meanwhile"); err != nil {
		b.endHook(ch)
		t.Fatalf("stop during a hook: %v", err)
	}
	b.endHook(ch)
	if _, err := os.Stat(recordedWorkspace(b, c.ID)); err == nil {
		t.Error("a workspace was recorded for a stopped card")
	}
	for _, k := range kinds(b.view(c.ID)) {
		if k == event.Claimed {
			t.Error("a stopped card was launched from the old decision")
		}
	}
	if got := b.view(c.ID).Card.Status; got != state.Stopped {
		t.Errorf("card is %s, want stopped", got)
	}
}

func TestFailedHookParksAfterTheLocksAreBack(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "prepare")
	c := b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	if _, err := engine.Open(b.deps).New(ctx, "meanwhile", ""); err != nil {
		t.Errorf("add during a hook: %v", err)
	}
	out := b.endHook(ch)
	got := b.view(c.ID).Card
	if got.Status != state.AwaitingHuman || got.Reason != engine.ReasonWorkspaceFailed {
		t.Fatalf("card %s (%s), want awaiting_human (workspace_failed)", got.Status, got.Reason)
	}
	if len(out.res.Cards) == 0 || !strings.Contains(strings.Join(out.res.Cards[0].Warnings, "\n"), "hook broke") {
		t.Errorf("no warning with the hook's stderr: %+v", out.res.Cards)
	}
}

func TestNoHookConfiguredCreatesNoHookLock(t *testing.T) {
	t.Parallel()
	b := newBench(t, strings.Replace(wsBoard, `workspace = ".berimbau/ws"`+"\n", "", 1), map[string]string{
		"agents/work": "true", "checks/look": "true", "checks/made": "true"})
	c := b.newCard("")
	b.tick()
	if _, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace.lock")); err == nil {
		t.Error("workspace.lock exists for a board with no hook")
	}
}

func TestCrashedHookLockIsFree(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	write(t, filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace.lock"), "")
	b.releaseHook()
	b.until(c.ID, "a running agent", agentRunning)
}

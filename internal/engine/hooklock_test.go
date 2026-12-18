package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

// hookBound is how long a test waits for something that must happen at once, or for a
// hook to start. A hook that never starts is a failure, not a hang. What it catches is a wait
// with no end (the hook is held until the test releases it), so it is long: a busy machine
// took more than 10 s.
const hookBound = time.Minute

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
  while [ -f "$OUT/holdrelease" ]; do sleep 0.02; done
  [ "$FAIL" = release ] && { echo "release broke" >&2; exit 1; }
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

// answersWithin is whether f returns within hookBound.
func answersWithin(f func()) bool {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(hookBound):
		return false
	}
}

func TestCommandsAnswerWhileAHookRuns(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	var addErr, statusErr error
	ok := answersWithin(func() {
		_, addErr = engine.Open(b.deps).New(ctx, "added meanwhile", "")
		_, statusErr = engine.Open(b.deps).Status(ctx)
	})
	b.endHook(ch) // the hook is released only now: the commands did not wait for it
	if !ok {
		t.Fatal("add and status did not answer while the hook ran")
	}
	if addErr != nil || statusErr != nil {
		t.Errorf("add: %v, status: %v", addErr, statusErr)
	}
}

func TestWorkspaceHookSkippedCardLeavesNoWarning(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	before := len(kinds(b.view(c.ID)))
	res, err := b.engine().Tick(ctx)
	if err != nil || res.Busy {
		b.endHook(ch)
		t.Fatalf("second tick: busy %v, %v", res.Busy, err)
	}
	if len(res.Warnings) > 0 {
		t.Errorf("tick warnings: %v", res.Warnings)
	}
	for _, cr := range res.Cards {
		if cr.Err != nil || len(cr.Warnings) > 0 {
			t.Errorf("card %s: err %v, warnings %v", cr.Card, cr.Err, cr.Warnings)
		}
	}
	if got := len(kinds(b.view(c.ID))); got != before {
		t.Errorf("the skipped card got %d new events", got-before)
	}
	b.endHook(ch)
}

func TestReleaseHookRunsWithoutLocks(t *testing.T) {
	for _, fail := range []string{"", "release"} {
		t.Run("fail="+fail, func(t *testing.T) {
			t.Parallel()
			b := gatedBench(t, fail)
			c := b.newCard("")
			// The card runs to its end with prepare ungated; the release hook holds until
			// holdrelease goes. Ticks run in the background because the one that sees the
			// card done goes on into its release hook.
			write(t, filepath.Join(b.out, "holdrelease"), "")
			b.releaseHook()
			write(t, filepath.Join(b.out, "go"), "")
			var stop atomic.Bool
			results := make(chan tickOut, 1000)
			go func() {
				defer close(results)
				e := b.engine()
				for !stop.Load() {
					res, err := e.Tick(ctx)
					results <- tickOut{res, err}
					time.Sleep(20 * time.Millisecond)
				}
			}()
			t.Cleanup(func() { stop.Store(true); os.Remove(filepath.Join(b.out, "holdrelease")) })
			eventually(t, "the release hook to start", func() bool {
				_, err := os.Stat(filepath.Join(b.out, "releases"))
				return err == nil
			})
			unlockP, okP := tryLock(t, filepath.Join(b.root, ".berimbau", "runs", ".lock"))
			if okP {
				unlockP()
			}
			unlockM, okM := tryLock(t, b.deps.Machine.LockPath)
			if okM {
				unlockM()
			}
			if !okP || !okM {
				t.Fatalf("a lock is held while the release hook runs: project free %v, machine free %v", okP, okM)
			}
			if _, err := os.Stat(recordedWorkspace(b, c.ID)); err != nil {
				t.Error("the record went before the hook ended")
			}
			stop.Store(true)
			os.Remove(filepath.Join(b.out, "holdrelease"))
			warned := false
			timeout := time.After(hookBound)
		drain:
			for {
				select {
				case o, open := <-results:
					if !open {
						break drain
					}
					if o.err != nil {
						t.Fatal(o.err)
					}
					for _, cr := range o.res.Cards {
						warned = warned || strings.Contains(strings.Join(cr.Warnings, "\n"), "release broke")
					}
				case <-timeout:
					t.Fatal("the tick did not end after its release hook was let go")
				}
			}
			if _, err := os.Stat(recordedWorkspace(b, c.ID)); err == nil {
				t.Error("the record is still there after the release")
			}
			if warned != (fail == "release") {
				t.Errorf("release warning %v, want %v", warned, fail == "release")
			}
		})
	}
}

func TestHookLockIsPerCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, wsBoard, map[string]string{
		"ws": `case $1 in
prepare)
  echo "$2" >> "$OUT/starts"
  if [ "$2" = "$(cat "$OUT/slow")" ]; then touch "$OUT/started"; while [ ! -f "$OUT/release" ]; do sleep 0.02; done; fi
  mkdir -p "$OUT/ws/$2"; echo "$OUT/ws/$2" ;;
esac`,
		"agents/work": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`,
		"checks/look": "true", "checks/made": "true",
	})
	b.deps.LockWait = time.Second
	b.deps.Machine = &engine.Machine{WIP: 2, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return 0, nil }}
	t.Cleanup(func() { b.releaseHook(); write(t, filepath.Join(b.out, "go"), "") })
	first, second := b.newCard(""), b.newCard("")
	write(t, filepath.Join(b.out, "slow"), first.ID)
	ch := b.tickInBackground()
	b.hookStarted()
	if !answersWithin(func() { b.tick() }) {
		b.endHook(ch)
		t.Fatal("the second tick waited on the first card's hook")
	}
	if _, err := os.Stat(recordedWorkspace(b, second.ID)); err != nil {
		t.Errorf("the second card's hook did not run while the first card's hook ran: %v", err)
	}
	if _, err := os.Stat(recordedWorkspace(b, first.ID)); err == nil {
		t.Error("the first card has a workspace before its hook ended")
	}
	b.endHook(ch)
}

func TestFailedHookTimesOutAndLeavesNoProcess(t *testing.T) {
	t.Parallel()
	board := strings.Replace(wsBoard, `exit = [{ check = "made" }]`, `exit = [{ check = "made" }]`+"\n"+`check_timeout = "1s"`, 1)
	b := newBench(t, board, map[string]string{
		"ws":          `sleep 600 & echo $! > "$OUT/childpid"; wait`,
		"agents/work": "true", "checks/look": "true", "checks/made": "true",
	})
	c := b.newCard("")
	res := b.tick()
	got := b.view(c.ID).Card
	if got.Status != state.AwaitingHuman || got.Reason != engine.ReasonWorkspaceFailed {
		t.Fatalf("card %s (%s), want awaiting_human (workspace_failed): %+v", got.Status, got.Reason, res.Cards)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(b.read("childpid")))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the hook's process group is gone", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

// elsewhereCount is a machine whose other boards' count and failure the test sets.
type elsewhereCount struct {
	n    atomic.Int64
	fail atomic.Bool
}

func (e *elsewhereCount) count(context.Context) (int, error) {
	if e.fail.Load() {
		return 0, errors.New("the other boards cannot be counted")
	}
	return int(e.n.Load()), nil
}

func TestWIPAcrossBoardsHoldsWhileAHookRuns(t *testing.T) {
	rows := []struct {
		name  string
		other func(e *elsewhereCount) // what the other boards do while this hook runs
		clear func(e *elsewhereCount) // what restores room
	}{
		{"another board launches meanwhile", func(e *elsewhereCount) { e.n.Store(1) }, func(e *elsewhereCount) { e.n.Store(0) }},
		{"the count fails after the hook", func(e *elsewhereCount) { e.fail.Store(true) }, func(e *elsewhereCount) { e.fail.Store(false) }},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			b := gatedBench(t, "")
			var e elsewhereCount
			b.deps.Machine = &engine.Machine{WIP: 1, LockPath: filepath.Join(b.out, "launch.lock"), Elsewhere: e.count}
			c := b.newCard("")
			ch := b.tickInBackground()
			b.hookStarted()
			row.other(&e) // the hook holds no slot yet, so another board may take the only one
			b.endHook(ch)
			for _, k := range kinds(b.view(c.ID)) {
				if k == event.Claimed {
					t.Fatal("the card launched although the machine had no room after the hook")
				}
			}
			row.clear(&e)
			b.until(c.ID, "a running agent", agentRunning)
		})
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

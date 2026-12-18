package engine_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

// slowTick is a bench whose one tick spends time in every phase it may hold its locks
// for: counting the other boards (300 ms), the workspace hook (300 ms) and an enter
// check that the tick waits for until the test releases it ($OUT/check).
func slowTick(t *testing.T) *bench {
	t.Helper()
	b := newBench(t, wsBoard, map[string]string{
		"ws":          "[ \"$1\" = prepare ] && sleep 0.3\n" + wsHook,
		"agents/work": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`,
		"checks/made": "exit 0",
		"checks/look": slowCheck,
	})
	release(t, b)
	b.deps.Config.InlineWait = 2 * time.Minute // a hang guard: the test releases the check itself
	b.deps.Machine = &engine.Machine{WIP: 2, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { time.Sleep(300 * time.Millisecond); return 0, nil }}
	return b
}

// TestTickLockHoldPerPhase measures what a tick holds the project lock for, by phase,
// and logs the table (go test -v). It is a measurement, not a guard: its old 1 s bound
// failed under load on 2026-12-09 (1.04 to 1.29 s) and still passed with the wait put
// back under the locks. TestNewDuringInlineCheckWait is the guard.
func TestTickLockHoldPerPhase(t *testing.T) {
	t.Parallel()
	b := slowTick(t)
	b.newCard("")
	started := b.waitSeen() // before the engine, which takes the hook when it is made
	e := b.engine()
	done := tickInBackground(e)
	<-started
	waitFrom := time.Now()
	time.Sleep(200 * time.Millisecond) // a wait the check is still unreleased for, to measure
	b.releaseCheck()
	released := time.Now()
	(<-done).must(t)
	held := engine.LastHeld(e)
	phases := make([]string, 0, len(held))
	for p := range held {
		phases = append(phases, p)
	}
	slices.Sort(phases)
	for _, p := range phases {
		t.Logf("%-10s %v", p, held[p].Round(time.Millisecond))
	}
	// The tick returned after the release, so it waited at least from the hook to then.
	if min := released.Sub(waitFrom); held["waitCheck"] < min-50*time.Millisecond {
		t.Fatalf("the tick waited %v for a check held for %v; did it wait at all?", held["waitCheck"], min)
	}
}

// waitBench is a bench with one card at pr whose enter check blocks until the test writes
// $OUT/check (releaseCheck), so the test, not the speed of the machine, decides when the
// check ends. The check then fails, which is a check_result.
func waitBench(t *testing.T) (*bench, string) {
	t.Helper()
	return waitBenchSaying(t, slowCheck+"; exit 1")
}

// releaseCheck ends the blocked enter check of waitBench.
func (b *bench) releaseCheck() { write(b.t, filepath.Join(b.out, "check"), "") }

// waitSeen runs a check-wait hook that closes the returned channel, once, per tick that waits.
func (b *bench) waitSeen() <-chan struct{} {
	started := make(chan struct{})
	var once sync.Once
	b.hook = func(point string) {
		if point == "check wait" {
			once.Do(func() { close(started) })
		}
	}
	return started
}

func waitBenchSaying(t testing.TB, check string) (*bench, string) {
	t.Helper()
	b := newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": check})
	release(t, b)
	// Only a hang guard: every test here ends the check itself, so the wait is as long as the
	// test needs to reach its condition, however slow the machine; a check that is never
	// released ends the tick after this and fails the test's count.
	b.deps.Config.InlineWait = 2 * time.Minute
	b.deps.LockWait = time.Second
	c := b.newCard("")
	b.moveToPR(c.ID)
	return b, c.ID
}

func (b *bench) checkResults(card string) int {
	b.t.Helper()
	return len(dataOf[event.CheckResultData](b.t, b.view(card), event.CheckResult))
}

func (b *bench) projectLock() string { return filepath.Join(b.root, ".berimbau", "runs", ".lock") }

// tickInBackground runs a tick on e and sends its result when it ends.
func tickInBackground(e *engine.Engine) <-chan tickEnd {
	done := make(chan tickEnd, 1)
	go func() {
		res, err := e.Tick(ctx)
		done <- tickEnd{res, err}
	}()
	return done
}

type tickEnd struct {
	res engine.TickResult
	err error
}

func (te tickEnd) must(t *testing.T) engine.TickResult {
	t.Helper()
	if te.err != nil {
		t.Fatal(te.err)
	}
	return te.res
}

func TestNewDuringInlineCheckWait(t *testing.T) {
	t.Parallel()
	b, card := waitBench(t)
	started := b.waitSeen()
	done := tickInBackground(b.engine())
	<-started
	// The check is still unreleased, so the tick is still in its wait: New must not need the
	// lock the wait dropped. A New that waited for the tick would block here until the
	// 2 minute budget and the check marker below would be missing.
	if _, err := engine.Open(b.deps).New(ctx, "during the wait", ""); err != nil {
		t.Fatalf("new during the check wait: %v", err)
	}
	select {
	case te := <-done:
		t.Fatalf("the tick ended before its check was released: %+v, %v", te.res, te.err)
	default:
	}
	b.releaseCheck()
	res := (<-done).must(t)
	if res.Busy {
		t.Fatalf("the tick was busy: %+v", res)
	}
	if n := b.checkResults(card); n != 1 {
		t.Fatalf("%d check results after the tick, want 1", n)
	}
}

func TestTickStopsBusyWhenLockTakenDuringWait(t *testing.T) {
	t.Parallel()
	b, card := waitBenchSaying(t, slowCheck+"; exit 1")
	var unhold func()
	b.hook = func(point string) {
		if point == "check wait" {
			unhold = holdLock(t, b.projectLock())
			write(t, filepath.Join(b.out, "check"), "")
		}
	}
	res, err := b.engine().Tick(ctx)
	if err != nil || !res.Busy {
		t.Fatalf("tick = %+v, %v; want Busy", res, err)
	}
	if n := b.checkResults(card); n != 0 {
		t.Fatalf("the busy tick recorded %d check results", n)
	}
	unhold()
	b.hook = nil
	b.tick()
	if n := b.checkResults(card); n != 1 {
		t.Fatalf("the next tick left %d check results, want 1", n)
	}
}

func TestTickRecountsElsewhereAfterWait(t *testing.T) {
	t.Parallel()
	b := newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": slowCheck})
	release(t, b)
	els := new(int)
	b.deps.Config.WIP = 1
	b.deps.Machine = &engine.Machine{WIP: 1, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return *els, nil }}
	c := b.newCard("")
	b.moveToPR(c.ID)
	b.hook = func(point string) {
		if point == "check wait" {
			*els = 1 // another board launched while this tick waited
			write(t, filepath.Join(b.out, "check"), "")
		}
	}
	b.tick()
	if got := b.view(c.ID).Card; got.Status != state.Idle || got.Step != "pr" {
		t.Fatalf("the card is %s at %s, want idle at pr: the machine is full", got.Status, got.Step)
	}
}

func TestWaitCheckRecheckAfterReacquire(t *testing.T) {
	t.Parallel()
	b, card := waitBenchSaying(t, slowCheck)
	b.hook = func(point string) {
		if point == "check wait" {
			if _, err := engine.Open(b.deps).Stop(ctx, card, "stopped during the wait"); err != nil {
				t.Error(err)
			}
			write(t, filepath.Join(b.out, "check"), "")
		}
	}
	b.tick()
	for _, k := range kinds(b.view(card)) {
		if k == event.Claimed {
			t.Fatalf("a stopped card was launched: %v", kinds(b.view(card)))
		}
	}
	if st := b.view(card).Card.Status; st == state.Running {
		t.Fatalf("a stopped card runs")
	}
}

func TestTwoTicksDuringCheckWaitRecordOnce(t *testing.T) {
	t.Parallel()
	b, card := waitBench(t)
	started := b.waitSeen()
	first := tickInBackground(b.engine())
	<-started
	secondWaits := b.waitSeen() // a second tick either waits on the same check or finds the board busy
	second := tickInBackground(b.engine())
	var late tickEnd
	var secondEnded bool
	select {
	case late = <-second:
		secondEnded = true
	case <-secondWaits:
	}
	b.releaseCheck()
	if !secondEnded {
		late = <-second
	}
	r1, r2 := (<-first).must(t), late.must(t)
	b.tick()
	if n := b.checkResults(card); n != 1 {
		t.Fatalf("%d check results (ticks: %+v, %+v), want exactly 1", n, r1, r2)
	}
}

func TestWaitCheckContextCancel(t *testing.T) {
	t.Parallel()
	b, _ := waitBench(t)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b.hook = func(point string) {
		if point == "check wait" {
			cancel()
		}
	}
	res, err := b.engine().Tick(cctx)
	got := err
	for _, c := range res.Cards {
		got = errors.Join(got, c.Err)
	}
	if !errors.Is(got, context.Canceled) {
		t.Fatalf("tick = %+v, %v; want the cancellation", res, err)
	}
	// Both locks are free again, each released once.
	b.hook = nil
	b.releaseCheck() // the check outlived the cancelled tick; let it end
	if res, err := b.engine().Tick(ctx); err != nil || res.Busy {
		t.Fatalf("the next tick = %+v, %v; the cancelled one kept a lock", res, err)
	}
}

func TestWaitCheckZeroBudget(t *testing.T) {
	t.Parallel()
	b, card := waitBenchSaying(t, slowCheck+"; exit 1") // still running when the tick ends
	b.deps.Config.InlineWait = 0
	waited := false
	b.hook = func(point string) { waited = waited || point == "check wait" }
	e := b.engine()
	if _, err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if waited {
		t.Fatal("a tick with inline_wait 0 dropped its locks to wait")
	}
	if n := b.checkResults(card); n != 0 {
		t.Fatalf("%d check results after a tick that does not wait", n)
	}
	if h := engine.LastHeld(e); h["waitCheck"] != 0 {
		t.Fatalf("waited %v", h["waitCheck"])
	}
}

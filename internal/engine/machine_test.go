package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

const machineStep = "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n"

// machineBench is a bench whose engine shares a machine: wip units, and a count of the
// other boards' units that a test changes through *els.
func machineBench(t *testing.T, wip, boardWIP int) (*bench, *int) {
	t.Helper()
	b := newBench(t, machineStep, map[string]string{"agents/wait": waiting})
	release(t, b)
	els := new(int)
	b.deps.Config.WIP = boardWIP
	b.deps.Machine = &engine.Machine{WIP: wip, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return *els, nil }}
	return b, els
}

func TestMachineWIPCountsOtherBoards(t *testing.T) {
	t.Parallel()
	b, els := machineBench(t, 1, 1)
	c := b.newCard("")
	*els = 1
	b.tick()
	if st := b.view(c.ID).Card.Status; st != state.Idle {
		t.Fatalf("with the machine full the card is %s, want idle", st)
	}
	*els = 0
	b.tick()
	if st := b.view(c.ID).Card.Status; st != state.Running {
		t.Fatalf("with room the card is %s, want running", st)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "done", is(state.Done))

	b2, els2 := machineBench(t, 2, 2)
	*els2 = 1
	c2 := b2.newCard("")
	b2.tick()
	if st := b2.view(c2.ID).Card.Status; st != state.Running {
		t.Fatalf("wip 2 with 1 elsewhere: %s, want running", st)
	}
}

func TestMaxWIPCapsBelowTheMachine(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 3, 3)
	b.deps.MaxWIP = 1
	cards := []string{b.newCard("").ID, b.newCard("").ID}
	b.tick()
	b.tick()
	if n := runningCards(t, b, cards...); n != 1 {
		t.Fatalf("%d running, want 1 (max_wip)", n)
	}
	if o, err := b.engine().Overview(ctx, false); err != nil || o.WIP != 1 {
		t.Fatalf("overview wip = %d, %v; want 1", o.WIP, err)
	}
}

func TestMaxWIPNeverRaisesTheBoardWIP(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 3, 1)
	b.deps.MaxWIP = 2
	if o, err := b.engine().Overview(ctx, false); err != nil || o.WIP != 1 {
		t.Fatalf("overview wip = %d, %v; want 1 (the board's wip)", o.WIP, err)
	}
}

func TestElsewhereErrorMeansNoRoom(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 1, 1)
	first := b.newCard("")
	b.tick()
	if st := b.view(first.ID).Card.Status; st != state.Running {
		t.Fatalf("first card %s, want running", st)
	}
	second := b.newCard("")
	b.deps.Machine.Elsewhere = func(context.Context) (int, error) { return 0, errors.New("boom") }
	write(t, filepath.Join(b.out, "go"), "")
	b.until(first.ID, "done", is(state.Done))
	res := b.tick()
	if len(res.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one", res.Warnings)
	}
	if st := b.view(second.ID).Card.Status; st != state.Idle {
		t.Fatalf("second card %s, want idle: nothing launches on an unknown", st)
	}
}

func TestReservationWorksAgainstMachineRoom(t *testing.T) {
	t.Parallel()
	b, _ := reserving(t, wait(0))
	els := 1
	b.deps.Machine = &engine.Machine{WIP: 3, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return els, nil }}
	heavy := b.cardIn("w3")
	newer := b.cardIn("w1")
	b.tick()
	b.want("idle idle", heavy, newer)
	els = 0
	b.tick()
	b.want("running idle", heavy, newer)
	b.finish(heavy, newer)
}

func TestAutoTakeFitsMachineRoom(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	els := 1
	b.deps.Machine = &engine.Machine{WIP: 1, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { return els, nil }}
	c := b.untaken()
	b.tick()
	if d := b.takens(c.ID); len(d) != 0 {
		t.Fatalf("taken with the machine full: %+v", d)
	}
	els = 0
	b.tick()
	if d := b.takens(c.ID); len(d) != 1 {
		t.Fatalf("not taken with room: %+v", d)
	}
}

func TestManualTickTakesTheLaunchLock(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 1, 1)
	c := b.newCard("")
	unhold := holdLock(t, b.deps.Machine.LockPath)
	pages := b.pages()
	res, err := b.engine().Tick(ctx)
	if err != nil || !res.Busy {
		t.Fatalf("tick = %+v, %v; want Busy", res, err)
	}
	if got := b.pages(); got != pages {
		t.Fatalf("a busy tick wrote %d pages", got-pages)
	}
	d := b.deps
	d.LockWait = 300 * time.Millisecond
	if _, err := engine.Open(d).New(ctx, "x", ""); err != nil {
		t.Fatalf("the project lock is still held: %v", err)
	}
	unhold()
	b.tick()
	if st := b.view(c.ID).Card.Status; st != state.Running {
		t.Fatalf("after release the card is %s, want running", st)
	}
}

func TestTickLockOrderIsProjectThenMachine(t *testing.T) {
	t.Parallel()
	b, _ := machineBench(t, 1, 1)
	b.newCard("")
	holdLock(t, filepath.Join(b.root, ".berimbau", "runs", ".lock"))
	res, err := b.engine().Tick(ctx)
	if err != nil || !res.Busy {
		t.Fatalf("tick = %+v, %v; want Busy", res, err)
	}
	f, err := os.OpenFile(b.deps.Machine.LockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return // never even created: not touched
		}
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("the machine lock was held: %v", err)
	}
}

func TestTwoTicksNeverOverfill(t *testing.T) {
	t.Parallel()
	a, _ := machineBench(t, 1, 1)
	c, _ := machineBench(t, 1, 1)
	lockPath := filepath.Join(t.TempDir(), "launch.lock")
	usedBy := func(other *bench) func(context.Context) (int, error) {
		return func(ctx context.Context) (int, error) {
			o, err := engine.Open(other.deps).Overview(ctx, false)
			return o.Used, err
		}
	}
	a.deps.Machine = &engine.Machine{WIP: 1, LockPath: lockPath, Elsewhere: usedBy(c)}
	c.deps.Machine = &engine.Machine{WIP: 1, LockPath: lockPath, Elsewhere: usedBy(a)}
	a.newCard("")
	c.newCard("")
	var wg sync.WaitGroup
	for _, b := range []*bench{a, c} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.engine().Tick(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := a.used() + c.used(); n != 1 {
		t.Fatalf("%d units in use across both boards, want 1", n)
	}
}

func TestEnvFits(t *testing.T) {
	for _, c := range []struct {
		name                                     string
		taken, elsewhere, units, wip, machineWIP int
		want                                     bool
	}{
		{"alone", 0, 0, 1, 1, 0, true},
		{"board full", 1, 0, 1, 1, 0, false},
		{"cap 1, 2 elsewhere, machine 3", 0, 2, 1, 1, 3, true},
		{"machine full", 1, 2, 1, 2, 3, false},
		{"elsewhere fills the machine", 0, 3, 1, 1, 3, false},
		{"no machine limit ignores elsewhere", 0, 9, 1, 1, 0, true},
		{"weight 2 does not fit", 0, 2, 2, 3, 3, false},
	} {
		env := engine.Env{SlotsTaken: c.taken, Elsewhere: c.elsewhere, WIP: c.wip, MachineWIP: c.machineWIP}
		if got := env.Fits(c.units); got != c.want {
			t.Errorf("%s: fits = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRow14UsesTheMachineLimit(t *testing.T) {
	decide(t, []row{
		{"machine full", at(idleCard()).with(func(x *in) { x.env.WIP, x.env.MachineWIP, x.env.Elsewhere = 3, 2, 2 }),
			engine.NoRoom{Short: true}},
	})
}

func TestTooHeavyForTheMachine(t *testing.T) {
	decide(t, []row{
		{"heavier than the machine", at(idleCard()).with(func(x *in) { x.lim.Weight, x.env.WIP, x.env.MachineWIP = 2, 2, 1 }),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonTooHeavy,
				Detail: "step fix weighs 2, this machine holds 1 (wip in config.toml)"}},
	})
}

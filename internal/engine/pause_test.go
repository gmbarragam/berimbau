package engine_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

func pause(x *in) { x.env.Paused = true }

func TestPausedIdleStartsNothing(t *testing.T) {
	plain := board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "fixer"}}}
	workspaces := func(x *in) { x.env.Workspaces = true }
	full := func(x *in) { x.env.SlotsTaken = 1 }
	for _, x := range []in{
		at(idleCard()).inStep(plain),                  // a launch
		at(idleCard()),                                // an enter check
		at(idleCard()).inStep(checksOnly),             // a checks-only step's check
		at(idleCard()).inStep(plain).with(workspaces), // a workspace to prepare
	} {
		if a := engine.Decide(x.card, x.step, x.lim, x.facts, x.env); a == (engine.NoRoom{}) {
			t.Fatalf("not paused already gives %s", show(a))
		}
		decide(t, []row{
			{"paused", x.with(pause), engine.NoRoom{}},
			{"paused and full: not short, so no waiting age", x.with(pause).with(full), engine.NoRoom{}},
		})
	}
}

func TestPausedInterruptedDoesNotResume(t *testing.T) {
	resumable := interruptedCard(run(runA, me), 0)
	if x := at(resumable); func() bool {
		_, ok := engine.Decide(x.card, x.step, x.lim, x.facts, x.env).(engine.Launch)
		return !ok
	}() {
		t.Fatal("the card is not resumable without the pause")
	}
	decide(t, []row{
		{"resumable", at(resumable).with(pause), engine.Nothing{}},
		{"resumes used up", at(interruptedCard(run(runA, me), limits.MaxResumes)).with(pause),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonResumesExhausted}},
	})
}

const pauseSteps = "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\nexit = [{ check = \"ok\" }]\nnext = \"more\"\n\n" +
	"[[step]]\nid = \"more\"\nagents = [{ name = \"wait\" }]\n"

func TestPausedRunningFinishes(t *testing.T) {
	t.Parallel()
	b := newBench(t, pauseSteps, map[string]string{
		"agents/wait": `while [ ! -f "$OUT/go" ]; do sleep 0.05; done`,
		"checks/ok":   `echo ran >> "$OUT/checks"`,
	})
	c := b.newCard("")
	b.until(c.ID, "running", agentRunning)
	b.deps.Paused = true
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "at the next step", func(c state.Card) bool { return c.Step == "more" && len(c.Open) == 0 })
	b.tick()
	v := b.view(c.ID)
	claims := 0
	for _, k := range kinds(v) {
		if k == event.Claimed {
			claims++
		}
	}
	if v.Card.Status != state.Idle || claims != 1 || b.read("checks") != "ran\n" {
		t.Fatalf("status %s, %d claims, checks %q: %v", v.Card.Status, claims, b.read("checks"), kinds(v))
	}
}

func TestPausedFinishedCheckHoldsNoRoom(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nenter = [{ check = \"slow\" }]\nagents = [{ name = \"once\" }]\n", map[string]string{
		"checks/slow": `while [ ! -f "$OUT/go" ]; do sleep 0.05; done`,
		"agents/once": "true",
	})
	b.deps.Config.InlineWait = 0
	c := b.newCard("")
	b.tick()
	used := func() int {
		o, err := b.engine().Overview(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		return o.Used
	}
	b.deps.Paused = true
	if n := used(); n != 1 {
		t.Fatalf("a check in flight uses %d, want 1", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.checkExited(c.ID, 1)
	if n := used(); n != 0 {
		t.Errorf("a paused card with a finished check uses %d, want 0", n)
	}
	b.deps.Paused = false
	if n := used(); n != 1 {
		t.Errorf("resumed, it uses %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", c.ID, "jobs")); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))
}

// A check whose supervisor died may have left processes behind, with no deadline on
// them: a paused board kills them and does not run the check again.
func TestPausedKillsADeadCheck(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nenter = [{ check = \"slow\" }]\nagents = [{ name = \"once\" }]\n", map[string]string{
		"checks/slow": `echo ran >> "$OUT/checks"; exec sleep 30`,
		"agents/once": "true",
	})
	b.deps.Config.InlineWait = 0
	c := b.newCard("")
	b.tick()
	b.waitFor("checks")
	found, err := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", c.ID, "jobs", "*", "*"))
	if err != nil || len(found) != 1 {
		t.Fatal(found, err)
	}
	p, err := contract.ReadProc(found[0])
	if err != nil {
		t.Fatal(err)
	}
	b.deps.Paused = true
	if err := syscall.Kill(p.Supervisor.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the supervisor to die", func() bool { return !proc.Alive(sys, p.Supervisor) })
	b.tick()
	eventually(t, "the check's group to be gone", func() bool { return !groupLeft(p.Agent) })
	if _, err := os.Stat(found[0]); !os.IsNotExist(err) {
		t.Errorf("the job directory is left: %v", err)
	}
	b.tick()
	if v := b.view(c.ID); v.Card.Status != state.Idle || b.read("checks") != "ran\n" {
		t.Errorf("status %s, checks %q: %v", v.Card.Status, b.read("checks"), kinds(v))
	}
}

func TestPausedDoesNotAutoTake(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	b.deps.Paused = true
	c := b.untaken()
	res := b.tick()
	if len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldNeedsTake {
		t.Fatalf("tick = %+v, want the needs_take hold", res)
	}
	if v := b.view(c.ID); len(v.Records) != 1 || v.AutoTakeable {
		t.Errorf("events %v, auto takeable %v", kinds(v), v.AutoTakeable)
	}
}

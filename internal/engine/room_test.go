package engine_test

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

// perStep is an agent that holds its card running until the test ends that card's run
// of that step, with the exit code the test wrote.
const perStep = `g="$OUT/go-$BERIMBAU_CARD_ID-$BERIMBAU_STEP"
while [ ! -f "$g" ] && [ ! -f "$OUT/go" ]; do sleep 0.02; done
[ ! -f "$g" ] || exit $(cat "$g")`

const (
	fixOnly = "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n"
	fixShip = "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\nnext = \"ship\"\n" +
		"[[step]]\nid = \"ship\"\nagents = [{ name = \"wait\" }]\n"
)

func perStepBench(t *testing.T, board string) *bench {
	t.Helper()
	b := newBench(t, board, map[string]string{"agents/wait": perStep})
	release(t, b)
	return b
}

// exitRun ends card's active run of a perStep agent with code and waits for its
// exit.json, so the next tick finds the run ended.
func (b *bench) exitRun(card, code string) {
	b.t.Helper()
	b.openGate(card, "go-"+card+"-"+b.view(card).Card.Step, code)
}

// openGate writes the file card's active run waits for and waits for the run's
// exit.json.
func (b *bench) openGate(card, gate, content string) {
	b.t.Helper()
	c := b.view(card).Card
	if c.Active == nil {
		b.t.Fatalf("card %s has no run to end: %s/%s", card, c.Status, c.Phase)
	}
	// Renamed into place: the agent reads the exit code as soon as the file exists, and
	// an empty one would end it with a failure.
	path := filepath.Join(b.out, gate)
	write(b.t, path+".tmp", content)
	if err := os.Rename(path+".tmp", path); err != nil {
		b.t.Fatal(err)
	}
	exit := filepath.Join(b.root, ".berimbau", "runs", card, c.Active.ID, contract.ExitFile)
	eventually(b.t, "the run's exit.json", func() bool { _, err := os.Stat(exit); return err == nil })
}

// behind is wip 1 with the newer card running, a still newer one idle, and the oldest
// taken last, so it waits.
func behind(t *testing.T, b *bench) (oldest, running, newest string) {
	t.Helper()
	oldest = b.untaken().ID
	running = b.newCard("").ID
	b.tick()
	b.wantStatus(running, state.Running)
	newest = b.newCard("").ID
	b.take(oldest)
	return oldest, running, newest
}

func TestASlotFreedMidTickGoesToTheOldestWaitingCard(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixOnly)
	a, newer, newest := behind(t, b)

	b.exitRun(newer, "0")
	b.tick()
	b.wantStatus(newer, state.Done)
	b.wantStatus(a, state.Running)
	b.wantStatus(newest, state.Idle)
}

func TestAnAdvancingCardYieldsToAnOlderWaitingCard(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixShip)
	a, newer, _ := behind(t, b)

	b.exitRun(newer, "0")
	b.tick()
	b.wantStatus(newer, state.Idle)
	b.wantStatus(a, state.Running)
	if step, other := b.view(newer).Card.Step, b.view(a).Card.Step; step != "ship" || other != "fix" {
		t.Fatalf("the newer card is in %s and the older in %s, want ship and fix", step, other)
	}
}

func TestAnOlderCardKeepsTheRoomAcrossItsSteps(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixShip)
	a := b.newCard("").ID
	b.tick()
	newer := b.newCard("").ID

	b.exitRun(a, "0")
	b.tick()
	b.wantStatus(a, state.Running)
	b.wantStatus(newer, state.Idle)
	if step := b.view(a).Card.Step; step != "ship" {
		t.Fatalf("the older card is in %s, want ship", step)
	}
}

func TestAParkedRunFreesTheSlotForAnOlderCard(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixOnly)
	a, newer, newest := behind(t, b)

	b.exitRun(newer, "76")
	b.tick()
	b.wantStatus(newer, state.AwaitingHuman)
	b.wantStatus(a, state.Running)
	b.wantStatus(newest, state.Idle)
}

func TestAFailedCheckFreesTheSlotForAnOlderCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": slowCheck + "\nexit 1"})
	b.deps.Config.InlineWait = 0
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	a := b.untaken().ID
	newer := b.newCard("").ID
	b.moveToPR(newer)
	b.tick()
	newest := b.newCard("").ID
	b.take(a)

	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(newer, 1)
	b.tick()
	if got := b.view(newer).Card; got.Status != state.AwaitingHuman || got.Reason != "enter_check_fail" {
		t.Fatalf("the card with the failed check is %s (%s), want parked enter_check_fail", got.Status, got.Reason)
	}
	b.wantStatus(a, state.Running)
	b.wantStatus(newest, state.Idle)
}

func TestAFreedSlotDoesNotRerunAnOlderCards75(t *testing.T) {
	t.Parallel()
	b := newBench(t, slowPR, map[string]string{"agents/wait": perStep,
		"checks/slow": `echo x >> "$OUT/runs"; ` + slowCheck + "\nexit 75"})
	b.deps.Config.InlineWait = 0
	release(t, b)
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "check"), nil, 0o644) })
	a, newer := b.newCard("").ID, b.newCard("").ID
	b.moveToPR(a)
	b.tick()
	write(t, filepath.Join(b.out, "check"), "")
	b.checkExited(a, 1)
	b.tick()
	b.wantStatus(newer, state.Running)

	newest := b.newCard("").ID
	b.exitRun(newer, "0")
	b.tick()
	b.wantStatus(newest, state.Running)
	b.wantStatus(a, state.Idle)
	if got := b.read("runs"); got != "x\n" {
		t.Fatalf("the check ran %q, want once", got)
	}
}

func TestAnInterruptedRunResumesBeforeAWaitingCard(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixOnly)
	a, newer, _ := behind(t, b)
	r := b.view(newer).Card.Active
	if r == nil || r.Started == nil {
		t.Fatalf("no started run to interrupt: %+v", b.view(newer).Card)
	}
	if err := syscall.Kill(r.Started.Supervisor.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the supervisor to die", func() bool { return !proc.Alive(sys, r.Started.Supervisor) })

	b.tick()
	if got := b.view(newer).Card; got.Status != state.Running || got.Resumes != 1 {
		t.Fatalf("the interrupted card is %s after %d resumes, want running after 1", got.Status, got.Resumes)
	}
	b.wantStatus(a, state.Idle)
}

// The older card is short of room only until the newer one's run is collected, so it
// must not reserve and hold back a card that fits beside it.
func TestACardWhoseRoomFreesInTheSameTickDoesNotReserve(t *testing.T) {
	t.Parallel()
	var atOnce time.Duration
	b, _ := reserving(t, &atOnce)
	a := b.untaken().ID
	heavy := b.cardIn("w3")
	b.tick()
	b.wantStatus(heavy, state.Running)
	newest := b.cardIn("w1")
	b.take(a)

	b.openGate(heavy, "go-"+heavy, "")
	b.tick()
	b.want("running running", a, newest)
}

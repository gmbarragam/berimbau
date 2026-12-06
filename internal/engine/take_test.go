package engine_test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/state"
)

func (b *bench) pages() int {
	b.t.Helper()
	rows, err := b.files.List(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return len(rows)
}

// refusedTake fails unless take refuses with exactly want and writes no page.
func (b *bench) refusedTake(d engine.Deps, card, want string) {
	b.t.Helper()
	before := b.pages()
	_, err := engine.Open(d).Take(ctx, card)
	if err == nil || err.Error() != want {
		b.t.Fatalf("take = %v, want %q", err, want)
	}
	if n := b.pages() - before; n != 0 {
		b.t.Fatalf("a refused take wrote %d pages", n)
	}
}

// untaken creates a card nobody has taken.
func (b *bench) untaken() state.Card {
	b.t.Helper()
	c, err := engine.Open(b.deps).New(ctx, "a card", "")
	if err != nil {
		b.t.Fatal(err)
	}
	return c
}

func (b *bench) hold(card string) *engine.Hold { return b.view(card).Hold }

const waiter = `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`

func TestTakeRefusals(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\n"
	b := newBench(t, board, map[string]string{"agents/wait": waiter})
	other := b.checkout()

	cancelled := b.untaken()
	if _, err := b.engine().Cancel(ctx, cancelled.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refusedTake(b.deps, cancelled.ID, "card "+cancelled.ID+" is cancelled")

	running := b.newCard("")
	r := b.until(running.ID, "a running agent", agentRunning).Active
	b.refusedTake(other, running.ID, fmt.Sprintf("card %s is running in checkout %s on laptop: stop it there first", running.ID, r.Checkout))

	b.fake.SetDirty(true)
	b.refusedTake(b.deps, running.ID, "`.berimbau/` has uncommitted changes")
	b.fake.SetDirty(false)

	if _, err := b.engine().Stop(ctx, running.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refusedTake(b.deps, running.ID, "run "+r.ID+" is still stopping: run `berimbau tick`, then take")

	fresh := b.untaken()
	b.take(fresh.ID)
	before := b.pages()
	if took, err := b.engine().Take(ctx, fresh.ID); err != nil || !slices.Equal(took.Notes, []string{"already taken here"}) || b.pages() != before {
		t.Fatalf("a second take: %+v, %v, %d new pages", took, err, b.pages()-before)
	}

	b.fake.Push(board + "# t2\n")
	published := b.activate(other).Plan
	b.refusedTake(b.deps, fresh.ID, fmt.Sprintf("flow outdated: this checkout's `.berimbau/` is %s, the board runs %[2]s: "+
		"run `berimbau update` if this branch's upstream has %[2]s or a newer flow, or switch to (or merge in) a branch that has %[2]s",
		flow.Short(published.From), flow.Short(published.To)))

	b.activate(b.deps)
	b.fake.Push("min_engine = \"9.0.0\"\n" + board)
	b.activate(b.deps)
	b.refusedTake(b.deps, fresh.ID, "board needs engine ≥ 9.0.0: install a newer berimbau")
	b.until(running.ID, "the stopped run closed", func(c state.Card) bool { return len(c.Open) == 0 })
}

func TestTakeRefusesADoneCardAndANeverActiveFlow(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\n", nil)
	done := b.until(b.newCard("").ID, "done", is(state.Done))
	b.refusedTake(b.deps, done.ID, "card "+done.ID+" is done")

	p := newProject(t)
	c, err := p.engine().New(ctx, "never activated", "")
	if err != nil {
		t.Fatal(err)
	}
	refused(t, p, "no active flow version: run `berimbau update`", func() (engine.Took, error) { return p.engine().Take(ctx, c.ID) })
}

// TestUntakenCardRunsNothing: no consent, no agent and no check, and no event, until
// someone takes it.
func TestUntakenCardRunsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nenter = [{ check = \"ready\" }]\nagents = [{ name = \"fixer\" }]\n", map[string]string{
		"checks/ready": `echo x >> "$OUT/checked"`, "agents/fixer": `echo x >> "$OUT/ran"`})
	c := b.untaken()
	for range 3 {
		res := b.tick()
		if len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldNeedsTake || len(res.Cards[0].Acts) != 0 {
			t.Fatalf("tick on an untaken card: %+v", res.Cards)
		}
	}
	if k := kinds(b.view(c.ID)); !slices.Equal(k, []event.Kind{event.CardCreated}) || b.read("checked") != "" || b.read("ran") != "" {
		t.Fatalf("an untaken card got %v, checked %q, ran %q", k, b.read("checked"), b.read("ran"))
	}
	b.take(c.ID)
	b.until(c.ID, "done", is(state.Done))
	if b.read("checked") != "x\n" || b.read("ran") != "x\n" {
		t.Fatalf("after take: checked %q, ran %q", b.read("checked"), b.read("ran"))
	}
}

// TestStepConsentEndsWithItsStep: consent = "step" runs one step; the next waits for
// another take.
func TestStepConsentEndsWithItsStep(t *testing.T) {
	t.Parallel()
	b := newBench(t, twoSteps, map[string]string{"agents/ok": `echo "$BERIMBAU_STEP" >> "$OUT/ran"`})
	b.deps.Config.Consent = "step"
	c := b.newCard("")
	b.until(c.ID, "step build", func(c state.Card) bool { return c.Step == "build" && c.Status == state.Idle })
	b.tick()
	if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldNeedsTake || !strings.HasSuffix(h.Detail, "for step build") || b.read("ran") != "plan\n" {
		t.Fatalf("at step build: hold %+v, ran %q", h, b.read("ran"))
	}
	if took := b.take(c.ID); took.Consent.Scope != "step" || took.Consent.Epoch != took.Epoch {
		t.Fatalf("consent %+v", took.Consent)
	}
	b.until(c.ID, "done", is(state.Done))
	if b.read("ran") != "plan\nbuild\n" {
		t.Fatalf("ran %q", b.read("ran"))
	}
}

// TestNewActiveFlowHoldsTheCardUntilTakenAgain: a card taken on t1 holds flow_changed
// once t2 is active, and a take re-pins it.
func TestNewActiveFlowHoldsTheCardUntilTakenAgain(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\n"
	b := newBench(t, board, map[string]string{"agents/ok": `echo x >> "$OUT/ran"`})
	c := b.newCard("")
	b.fake.Push(board + "# t2\n")
	if rep := b.activate(b.deps); !slices.Equal(rep.Pinned, []string{c.ID}) {
		t.Fatalf("update listed %v as pinned to another flow, want the card", rep.Pinned)
	}
	for range 2 {
		res := b.tick()
		if len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldFlowChanged {
			t.Fatalf("tick: %+v", res.Cards)
		}
	}
	if b.read("ran") != "" || !slices.Equal(kinds(b.view(c.ID)), []event.Kind{event.CardCreated, event.Taken}) {
		t.Fatalf("a card held flow_changed ran %q, events %v", b.read("ran"), kinds(b.view(c.ID)))
	}
	if took := b.take(c.ID); took.FlowPin != flow.FakeTree(board+"# t2\n") {
		t.Fatalf("pin %s after take", took.FlowPin)
	}
	b.until(c.ID, "done", is(state.Done))
}

// TestLocalBehindHoldsUntilUpdate: another checkout published t2, so this one is
// outdated until its update pulls, which writes no card event.
func TestLocalBehindHoldsUntilUpdate(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\n"
	b := newBench(t, board, map[string]string{"agents/ok": "true"})
	other := b.checkout()
	c := b.newCard("")
	b.fake.Push(board + "# t2\n")
	b.activate(other)
	b.tick()
	before := kinds(b.view(c.ID))
	if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldFlowOutdated {
		t.Fatalf("hold %+v, want flow_outdated", h)
	}
	if rep := b.activate(b.deps); rep.Plan.Action != flow.Pull || rep.Event != "" {
		t.Fatalf("update %+v, want a pull", rep)
	}
	if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldFlowChanged || !slices.Equal(kinds(b.view(c.ID)), before) {
		t.Fatalf("after the pull: hold %+v, events %v; want flow_changed and no new event", h, kinds(b.view(c.ID)))
	}
}

func TestDirtyFlowHolds(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\n", map[string]string{"agents/ok": `echo x >> "$OUT/ran"`})
	c := b.newCard("")
	b.fake.SetDirty(true)
	res := b.tick()
	if len(res.Cards) != 1 || *res.Cards[0].Hold != (engine.Hold{Reason: engine.HoldFlowDirty, Detail: "`.berimbau/` has uncommitted changes"}) {
		t.Fatalf("tick: %+v", res.Cards)
	}
	if b.read("ran") != "" || len(kinds(b.view(c.ID))) != 2 {
		t.Fatalf("a dirty flow ran %q, wrote %v", b.read("ran"), kinds(b.view(c.ID)))
	}
	b.fake.SetDirty(false)
	b.until(c.ID, "done", is(state.Done))
}

// TestEngineTooOldHoldsButALiveRunFinishes: min_engine above this engine holds every
// card and refuses take, while the run already going is still recorded.
func TestEngineTooOldHoldsButALiveRunFinishes(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\nnext = \"ship\"\n\n[[step]]\nid = \"ship\"\n"
	b := newBench(t, board, map[string]string{"agents/wait": waiter})
	c := b.newCard("")
	b.until(c.ID, "a running agent", agentRunning)
	b.fake.Push("min_engine = \"9.0.0\"\n" + board)
	if rep := b.activate(b.deps); !rep.TooOld || rep.MinEngine != "9.0.0" {
		t.Fatalf("update %+v, want too old for 9.0.0", rep)
	}
	b.refusedTake(b.deps, c.ID, "board needs engine ≥ 9.0.0: install a newer berimbau")
	write(t, filepath.Join(b.out, "go"), "")
	got := b.until(c.ID, "the run recorded", func(c state.Card) bool { return c.Phase == state.Exit && len(c.Open) == 0 })
	res := b.tick()
	if got.Step != "fix" || len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldEngineTooOld {
		t.Fatalf("card %+v, tick %+v", got, res.Cards)
	}
	if o := outcomes(t, b.view(c.ID)); !slices.Equal(o, []string{"done"}) || slices.Contains(kinds(b.view(c.ID)), event.StepEntered) {
		t.Fatalf("outcomes %v, events %v", o, kinds(b.view(c.ID)))
	}
}

// TestTakeResumesAStoppedRun: the run a stop took away comes back, with its token, on
// the same attempt.
func TestTakeResumesAStoppedRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"long\" }]\n", map[string]string{"agents/long": `
printf '%s|%s\n' "$BERIMBAU_ATTEMPT" "$BERIMBAU_RESUME" >> "$OUT/seen"
[ -n "$BERIMBAU_RESUME" ] && exit 0
printf '{"resume_token":"tok-1","resume":"agent --resume tok-1"}' > "$BERIMBAU_RUN_DIR/meta.json"
echo ready > "$OUT/ready"
exec sleep 30`})
	c := b.newCard("")
	b.until(c.ID, "a running agent", agentRunning)
	b.waitFor("ready")
	if _, err := b.engine().Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "the stopped run closed", func(c state.Card) bool { return c.Status == state.Stopped && len(c.Open) == 0 })
	if took := b.take(c.ID); took.Status != state.Interrupted || took.LastRun == nil || took.LastRun.ResumeToken != "tok-1" {
		t.Fatalf("after take: %+v", took)
	}
	b.until(c.ID, "done", is(state.Done))
	if got := b.read("seen"); got != "1|\n1|tok-1\n" {
		t.Fatalf("attempt|resume per run: %q", got)
	}
	if k := kinds(b.view(c.ID)); !slices.Contains(k, event.Resumed) {
		t.Fatalf("events %v, want a resumed run", k)
	}
}

// TestTwoCheckoutsTakeTurns: A takes and runs; B launches nothing until it takes the
// card, and then launches the next step's agent.
func TestTwoCheckoutsTakeTurns(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"plan\"\nagents = [{ name = \"wait\" }]\nnext = \"build\"\n\n[[step]]\nid = \"build\"\nagents = [{ name = \"ok\" }]\n",
		map[string]string{"agents/wait": waiter, "agents/ok": `echo "$BERIMBAU_PROJECT" > "$OUT/built"`})
	b.deps.Config.Consent = "step"
	desktop := b.checkout()
	tickB := func() engine.TickResult {
		res, err := engine.Open(desktop).Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	c := b.newCard("")
	b.until(c.ID, "a running agent", agentRunning)
	if res := tickB(); len(res.Cards) != 0 {
		t.Fatalf("B ticked a card A runs: %+v", res.Cards)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "step build, waiting for a take", func(c state.Card) bool { return c.Step == "build" && c.Status == state.Idle })
	if res := tickB(); len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldNeedsTake {
		t.Fatalf("B before its take: %+v", res.Cards)
	}
	if _, err := engine.Open(desktop).Take(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	b.tick()
	if b.read("built") != "" {
		t.Fatal("A launched after B took the card")
	}
	for end := time.Now().Add(20 * time.Second); b.view(c.ID).Card.Status != state.Done; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("B never finished the card: %+v", b.view(c.ID).Card)
		}
		tickB()
	}
	claims := dataOf[event.ClaimedData](t, b.view(c.ID), event.Claimed)
	if got := strings.TrimSpace(b.read("built")); got != desktop.Root || len(claims) != 2 {
		t.Fatalf("build ran in %q (want B's %s), claims %+v", got, desktop.Root, claims)
	}
}

package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/state"
	"berimbau/internal/store/filestore"
)

// as is d run by another person: their identity, and a store over the same pages
// that stamps them as the author.
func (b *bench) as(login string, d engine.Deps) engine.Deps {
	cfg := *d.Config
	cfg.Identity = login
	d.Config = &cfg
	d.Pages = &filestore.Store{Root: b.files.Root, Author: login, Scrub: b.files.Scrub}
	d.Actor.ID = login
	return d
}

// refuses fails unless cmd errs with exactly want and writes no page.
func (b *bench) refuses(want string, cmd func() error) {
	b.t.Helper()
	before := b.pages()
	if err := cmd(); err == nil || err.Error() != want {
		b.t.Fatalf("error = %v, want %q", err, want)
	}
	if n := b.pages() - before; n != 0 {
		b.t.Fatalf("a refused command wrote %d pages", n)
	}
}

func atGate(c state.Card) bool { return c.AtGate() && len(c.Open) == 0 }

func approve(d engine.Deps, card string) func() error {
	return func() error { _, err := engine.Open(d).Approve(ctx, card, ""); return err }
}

const gated = `
[[step]]
id = "review"
agents = [{ name = "work" }]
gate = "human"
owner = "github:ana"
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "ship" }]
`

func TestApproveRefusals(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)
	idle := b.untaken()
	b.refuses("card "+idle.ID+" is idle: there is no gate to approve", approve(b.deps, idle.ID))

	c := b.until(b.newCard("").ID, "the gate", atGate)
	b.refuses("the gate of step review belongs to github:ana; you are github:bob", approve(bob, c.ID))

	if _, err := b.engine().Approve(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refuses("card "+c.ID+" is running: there is no gate to approve", approve(b.deps, c.ID))
}

const toFix = `
[[step]]
id = "fix"
agents = [{ name = "fix" }]
next = "validate"

[[step]]
id = "validate"
exit = [{ check = "ok" }]
gate = "human"
owner = "github:ana"
`

func TestRejectRefusals(t *testing.T) {
	t.Parallel()
	b := newBench(t, toFix, map[string]string{"agents/fix": "true", "checks/ok": "true"})
	bob := b.as("github:bob", b.deps)
	reject := func(d engine.Deps, card, reason, to string) func() error {
		return func() error { _, err := engine.Open(d).Back(ctx, card, reason, to); return err }
	}
	idle := b.untaken()
	b.refuses("a reason is required", reject(b.deps, idle.ID, "  ", ""))
	stopped := b.untaken()
	if _, err := b.engine().Stop(ctx, stopped.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refuses("card "+stopped.ID+" is stopped: nothing to send back (use `move` for a stopped card)", reject(b.deps, stopped.ID, "use X", ""))

	c := b.until(b.newCard("").ID, "the validate gate", atGate)
	b.refuses("the gate of step validate belongs to github:ana; you are github:bob", reject(bob, c.ID, "use X", "fix"))
	b.refuses("step nope is not on the board", reject(b.deps, c.ID, "use X", "nope"))
	b.refuses("step validate has no agent to redo the work: use --to <step>", reject(b.deps, c.ID, "use X", ""))
	if files, _ := os.ReadDir(filepath.Join(b.root, ".berimbau", "runs", c.ID, "feedback")); len(files) != 0 {
		t.Fatalf("refused rejects left feedback files %v", files)
	}
}

func TestAssignRefusals(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)
	c := b.untaken()
	assign := func(d engine.Deps, card, to string) func() error {
		return func() error { _, err := engine.Open(d).Assign(ctx, card, to, false); return err }
	}
	for _, to := range []string{"gitlab:bob", "Bob", "github:", "github:" + strings.Repeat("a", 40), ""} {
		b.refuses(to+" is not github:<login>", assign(b.deps, c.ID, to))
	}
	b.refuses("card "+c.ID+" belongs to github:ana: only they can reassign it", assign(bob, c.ID, "bob"))

	done := b.until(b.newCard("").ID, "the gate", atGate)
	if err := approve(b.deps, done.ID)(); err != nil {
		t.Fatal(err)
	}
	b.until(done.ID, "done", is(state.Done))
	b.refuses("card "+done.ID+" is done", assign(b.deps, done.ID, "bob"))
}

// TestAssignTransfer: the card owner outranks the step's owner, so once ana gives the
// card to bob, her approve is refused and his passes.
func TestAssignTransfer(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)
	c := b.until(b.newCard("").ID, "the gate", atGate)
	got, err := b.engine().Assign(ctx, c.ID, "bob", false)
	if err != nil || got.Owner != "github:bob" || got.EffectiveOwner() != "github:bob" {
		t.Fatalf("assign: %+v, %v", got, err)
	}
	b.refuses("the gate of step review belongs to github:bob; you are github:ana", approve(b.deps, c.ID))
	if err := approve(bob, c.ID)(); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))
}

// TestGateApprovalReachesTheNextStep: bob cannot pass ana's gate; ana can, and the next
// step's agent reads her approval, with the judged run's fingerprint raw.
func TestGateApprovalReachesTheNextStep(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{
		"agents/work": `printf '{"fingerprint":"sha256:ab cd\\u00e9"}' > "$BERIMBAU_RUN_DIR/meta.json"`,
		"agents/ship": `cp "$BERIMBAU_APPROVALS" "$OUT/approvals"`,
	})
	bob := b.as("github:bob", b.deps)
	c := b.until(b.newCard("").ID, "the gate", atGate)
	for range 2 {
		if res := b.tick(); len(res.Cards) != 0 {
			t.Fatalf("a tick at the gate acted: %+v", res.Cards)
		}
	}
	b.refuses("the gate of step review belongs to github:ana; you are github:bob", approve(bob, c.ID))
	approved, err := b.engine().Approve(ctx, c.ID, "lgtm")
	if err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))

	var got []contract.Approval
	if err := json.Unmarshal([]byte(b.read("approvals")), &got); err != nil {
		t.Fatalf("approvals.json %q: %v", b.read("approvals"), err)
	}
	if len(got) != 1 {
		t.Fatalf("approvals.json %+v, want one approval", got)
	}
	a := got[0]
	if a.Event != approved.Head || a.Step != "review" || a.By != "github:ana" || a.At.IsZero() || a.Run == nil ||
		*a.Run != c.LastRun.ID || a.Fingerprint != "sha256:ab cdé" {
		t.Fatalf("approval %+v: want ana's on review, judging run %s, fingerprint raw", a, c.LastRun.ID)
	}
}

// TestRejectRerunsTheAgentWithTheReason: the step's agent runs again on a fresh
// epoch, attempt 1, with the reason as its feedback.
func TestRejectRerunsTheAgentWithTheReason(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{
		"agents/work": `printf '%s|%s\n' "$BERIMBAU_ATTEMPT" "$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"`,
		"agents/ship": "true",
	})
	c := b.until(b.newCard("").ID, "the gate", atGate)
	if _, err := b.engine().Back(ctx, c.ID, "use X", ""); err != nil {
		t.Fatal(err)
	}
	again := b.until(c.ID, "the gate again", atGate)
	if got := b.read("seen"); got != "1|\n1|use X\n" || again.Epoch == c.Epoch || again.Attempts != 0 {
		t.Fatalf("attempt|feedback per run %q; epoch %s → %s, attempts %d", got, c.Epoch, again.Epoch, again.Attempts)
	}
}

// TestRejectToAnEarlierStep: a validate gate has no agent, so its reject goes back to
// fix, whose agent reads the reason.
func TestRejectToAnEarlierStep(t *testing.T) {
	t.Parallel()
	b := newBench(t, toFix, map[string]string{
		"agents/fix": `printf '%s|%s\n' "$BERIMBAU_ATTEMPT" "$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"`,
		"checks/ok":  "true",
	})
	c := b.until(b.newCard("").ID, "the validate gate", atGate)
	back, err := b.engine().Back(ctx, c.ID, "use Y", "fix")
	if err != nil {
		t.Fatal(err)
	}
	if back.Step != "fix" || back.Status != state.Idle || back.Feedback == nil || back.Feedback.Text != "use Y" {
		t.Fatalf("after reject --to fix: %+v", back)
	}
	b.until(c.ID, "the validate gate again", atGate)
	if got := b.read("seen"); got != "1|\n1|use Y\n" {
		t.Fatalf("attempt|feedback per run %q", got)
	}
}

// TestMoveOutOfAnOwnedGate: bob's move is refused, and one he appends by hand is
// ignored; ana moves her own card.
func TestMoveOutOfAnOwnedGate(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)
	c := b.until(b.newCard("").ID, "the gate", atGate)
	b.refuses("the gate of step review belongs to github:ana; you are github:bob", func() error {
		_, err := engine.Open(bob).Move(ctx, c.ID, "ship", "")
		return err
	})

	l := &eventlog.Log{Pages: bob.Pages, IDs: ids.New(), Clock: ids.System(), Engine: engine.Version, Flow: "f0",
		Actor: engine.ActorOf(engine.Open(bob))}
	if err := l.Append(ctx, l.NewEvent(c.ID, c.Head, event.Moved, "ship", nil, event.MovedData{From: "review", To: "ship"}, nil)); err != nil {
		t.Fatal(err)
	}
	after := b.view(c.ID).Card
	if !after.AtGate() || after.Step != "review" || !strings.Contains(after.Warnings[len(after.Warnings)-1], "ignored moved") {
		t.Fatalf("after bob's hand-written move: %+v", after)
	}
	moved, err := b.engine().Move(ctx, c.ID, "ship", "")
	if err != nil || moved.Step != "ship" {
		t.Fatalf("ana's move: %+v, %v", moved, err)
	}
}

// TestApproveFromAnotherCheckout: the approval is a fact any checkout records; only the
// checkout the card is taken in makes the move.
func TestApproveFromAnotherCheckout(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": `echo x >> "$OUT/shipped"`})
	desk := b.checkout()
	c := b.until(b.newCard("").ID, "the gate", atGate)
	if _, err := engine.Open(desk).Approve(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	before := kinds(b.view(c.ID))
	for range 2 {
		if res, err := engine.Open(desk).Tick(ctx); err != nil || len(res.Cards) != 0 {
			t.Fatalf("the other checkout's tick: %+v, %v", res.Cards, err)
		}
	}
	if got := kinds(b.view(c.ID)); !slices.Equal(got, before) || before[len(before)-1] != event.Approved {
		t.Fatalf("events %v after the other checkout ticked, want %v", got, before)
	}
	b.until(c.ID, "done", is(state.Done))
	if b.read("shipped") != "x\n" {
		t.Fatalf("shipped %q", b.read("shipped"))
	}
}

// TestRejectCrashBeforeTheEvent: the feedback file comes first, so a crash before the
// event leaves an unused file, no event and the card where it was.
func TestRejectCrashBeforeTheEvent(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	c := b.until(b.newCard("").ID, "the gate", atGate)
	var hit atomic.Bool
	b.hook = func(p string) {
		if p == "before rejected" && hit.CompareAndSwap(false, true) {
			panic(crash(p))
		}
	}
	if !survive(func() { b.engine().Back(ctx, c.ID, "use X", "") }) {
		t.Fatal("reject never reached the point before its event")
	}
	files, err := os.ReadDir(filepath.Join(b.root, ".berimbau", "runs", c.ID, "feedback"))
	if err != nil || len(files) != 1 {
		t.Fatalf("feedback files %v, %v", files, err)
	}
	if data, _ := os.ReadFile(filepath.Join(b.root, ".berimbau", "runs", c.ID, "feedback", files[0].Name())); string(data) != "use X" {
		t.Fatalf("feedback file %q", data)
	}
	after := b.view(c.ID)
	if slices.Contains(kinds(after), event.Rejected) || !atGate(after.Card) {
		t.Fatalf("after the crash: events %v, card %+v", kinds(after), after.Card)
	}
	b.until(c.ID, "still at the gate", atGate)
	if _, err := b.engine().Back(ctx, c.ID, "use X", ""); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "the gate again", func(again state.Card) bool { return atGate(again) && again.Epoch != c.Epoch })
}

// afterDone: two steps with agents, then a checks-only last step that ana owns.
const afterDone = `
[[step]]
id = "plan"
agents = [{ name = "plan" }]
next = "fix"

[[step]]
id = "fix"
agents = [{ name = "fix" }]
next = "verify"

[[step]]
id = "verify"
exit = [{ check = "ok" }]
owner = "github:ana"
`

var afterDoneFiles = map[string]string{
	"agents/plan": `printf 'plan|%s\n' "$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"`,
	"agents/fix":  `printf 'fix|%s\n' "$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"`,
	"checks/ok":   "true",
}

// TestRejectReopensADoneCard: a defect found after done sends the card back to the last
// step it visited that has an agent (verify has none), with the reason as feedback; the
// reopened card ticks like any other and finishes again.
func TestRejectReopensADoneCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, afterDone, afterDoneFiles)
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	back, err := b.engine().Back(ctx, c.ID, "missed a case", "")
	if err != nil {
		t.Fatal(err)
	}
	if back.Step != "fix" || back.Status != state.Idle || back.Phase != state.Enter || back.Epoch == c.Epoch ||
		back.Feedback == nil || back.Feedback.Text != "missed a case" {
		t.Fatalf("after rejecting a done card: %+v", back)
	}
	b.until(c.ID, "done again", func(c state.Card) bool { return c.Status == state.Done && len(c.Visited) > 3 })
	if got := b.read("seen"); !strings.HasSuffix(got, "fix|missed a case\n") {
		t.Fatalf("agent runs %q: the reopened step's agent must read the reason", got)
	}
}

func TestRejectDoneCardToAnotherStep(t *testing.T) {
	t.Parallel()
	b := newBench(t, afterDone, afterDoneFiles)
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	back, err := b.engine().Back(ctx, c.ID, "the plan was wrong", "plan")
	if err != nil {
		t.Fatal(err)
	}
	if back.Step != "plan" || back.Status != state.Idle {
		t.Fatalf("after reject --to plan: %+v", back)
	}
	b.until(c.ID, "done again", func(c state.Card) bool { return c.Status == state.Done && len(c.Visited) > 3 })
	if got := b.read("seen"); !strings.Contains(got, "plan|the plan was wrong\n") {
		t.Fatalf("agent runs %q", got)
	}
}

func TestRejectDoneCardRefusals(t *testing.T) {
	t.Parallel()
	b := newBench(t, afterDone, afterDoneFiles)
	bob := b.as("github:bob", b.deps)
	reject := func(d engine.Deps, card string) func() error {
		return func() error { _, err := engine.Open(d).Back(ctx, card, "use X", ""); return err }
	}
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	b.refuses("the gate of step verify belongs to github:ana; you are github:bob", reject(bob, c.ID))

	gone := b.until(b.newCard("").ID, "done", is(state.Done))
	if _, err := b.engine().Cancel(ctx, gone.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refuses("card "+gone.ID+" is cancelled", reject(b.deps, gone.ID))
}

const asks = `
[[step]]
id = "ask"
agents = [{ name = "ask" }]
exit = [{ check = "ok" }]
owner = "github:ana"
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "ship" }]
`

var asksFiles = map[string]string{
	"agents/ask":  `echo ask >> "$OUT/ask"; exit 76`,
	"agents/ship": `echo ship >> "$OUT/ship"`,
	"checks/ok":   `echo ran >> "$OUT/ran"`,
}

func needsAPerson(c state.Card) bool { return c.AgentNeedsHuman() && len(c.Open) == 0 }

// TestApproveAnswersAnAgentThatNeedsAPerson: the step goes on as if the run had
// succeeded, into its exit checks, which still guard it; the agent is not run again.
func TestApproveAnswersAnAgentThatNeedsAPerson(t *testing.T) {
	t.Parallel()
	b := newBench(t, asks, asksFiles)
	c := b.until(b.newCard("").ID, "needs a person", needsAPerson)
	if res := b.tick(); len(res.Cards) != 0 {
		t.Fatalf("a tick on a card waiting for a person acted: %+v", res.Cards)
	}
	after, err := b.engine().Approve(ctx, c.ID, "done by hand")
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != state.Running || after.Phase != state.Exit || after.Epoch != c.Epoch || after.GateApproved ||
		len(after.Approvals) != 1 || after.Approvals[0].Run == nil || *after.Approvals[0].Run != c.LastRun.ID {
		t.Fatalf("after approve: %+v", after)
	}
	if got := b.read("ran"); got != "" {
		t.Fatalf("exit checks ran before the next tick: %q", got)
	}
	b.until(c.ID, "done", is(state.Done))
	if b.read("ran") != "ran\n" || b.read("ask") != "ask\n" || b.read("ship") != "ship\n" {
		t.Fatalf("checks %q, ask %q, ship %q: want each once", b.read("ran"), b.read("ask"), b.read("ship"))
	}
}

// sleeper records its pid and the feedback it was given, then waits for $OUT/go.
const sleeper = `echo $$ >> "$OUT/pids"
printf '%s\n' "$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"
while [ ! -f "$OUT/go" ]; do sleep 0.02; done`

const sleeperBoard = "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n"

// pidGone waits for the process the test's script recorded to be gone.
func (b *bench) pidGone(pid int) {
	b.t.Helper()
	eventually(b.t, fmt.Sprintf("pid %d to be gone", pid), func() bool { return syscall.Kill(pid, 0) != nil })
}

func (b *bench) pids() []int {
	var out []int
	for _, f := range strings.Fields(b.read("pids")) {
		n, err := strconv.Atoi(f)
		if err != nil {
			b.t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func TestBackStopsARunningRunAndRestartsWithTheReason(t *testing.T) {
	t.Parallel()
	b := newBench(t, sleeperBoard, map[string]string{"agents/sleeper": sleeper})
	c := b.until(b.newCard("").ID, "a running agent", agentRunning)
	b.waitFor("pids")
	first := b.pids()[0]
	back, err := b.engine().Back(ctx, c.ID, "use X", "")
	if err != nil {
		t.Fatal(err)
	}
	if back.Status != state.Idle || back.Active != nil || back.Attempts != 0 || back.Feedback == nil || back.Feedback.Text != "use X" {
		t.Fatalf("after back: %+v", back)
	}
	b.pidGone(first)
	again := b.until(c.ID, "the agent running again", func(c state.Card) bool { return agentRunning(c) && c.Epoch == back.Epoch })
	b.waitFor("seen")
	eventually(t, "the second run to read its feedback", func() bool { return b.read("seen") == "\nuse X\n" })
	if again.Active == nil || again.Active.ID == "" {
		t.Fatalf("no active run: %+v", again)
	}
	if files, _ := os.ReadDir(filepath.Join(b.root, ".berimbau", "runs", c.ID, "feedback")); len(files) != 1 {
		t.Fatalf("feedback files %v, want one", files)
	}
	if err := os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))
}

func TestBackFromIdle(t *testing.T) {
	t.Parallel()
	b := newBench(t, sleeperBoard, map[string]string{"agents/sleeper": sleeper})
	c := b.newCard("")
	if c.Status != state.Idle {
		t.Fatalf("setup: %s", c.Status)
	}
	back, err := b.engine().Back(ctx, c.ID, "use Y", "")
	if err != nil {
		t.Fatal(err)
	}
	if back.Status != state.Idle || back.Epoch == c.Epoch || back.Feedback == nil || back.Feedback.Text != "use Y" {
		t.Fatalf("after back: %+v", back)
	}
	b.until(c.ID, "the agent running", agentRunning)
	eventually(t, "the run to read its feedback", func() bool { return b.read("seen") == "use Y\n" })
	if err := os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))
}

func TestBackFromInterrupted(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"long\" }]\n", map[string]string{"agents/long": `
[ -n "$BERIMBAU_FEEDBACK" ] && cat "$BERIMBAU_FEEDBACK" >> "$OUT/seen"
[ -n "$BERIMBAU_FEEDBACK" ] && exit 0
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
	if took := b.take(c.ID); took.Status != state.Interrupted {
		t.Fatalf("setup: %s", took.Status)
	}
	back, err := b.engine().Back(ctx, c.ID, "use Z", "")
	if err != nil {
		t.Fatal(err)
	}
	if back.Status != state.Idle || back.Active != nil || back.Attempts != 0 || back.Feedback == nil || back.Feedback.Text != "use Z" {
		t.Fatalf("after back: %+v", back)
	}
	b.until(c.ID, "done", is(state.Done))
	if got := b.read("seen"); !strings.Contains(got, "use Z") {
		t.Fatalf("the agent never saw the reason: %q", got)
	}
}

func TestBackToAnotherStepFromRunning(t *testing.T) {
	t.Parallel()
	b := newBench(t, `
[[step]]
id = "plan"
agents = [{ name = "ok" }]
next = "build"

[[step]]
id = "build"
agents = [{ name = "sleeper" }]
`, map[string]string{"agents/ok": "true", "agents/sleeper": sleeper})
	c := b.until(b.newCard("").ID, "build running", func(c state.Card) bool { return agentRunning(c) && c.Step == "build" })
	b.waitFor("pids")
	first := b.pids()[0]
	back, err := b.engine().Back(ctx, c.ID, "replan", "plan")
	if err != nil {
		t.Fatal(err)
	}
	if back.Step != "plan" || back.Status != state.Idle || back.Feedback == nil || back.Feedback.Text != "replan" {
		t.Fatalf("after back --to plan: %+v", back)
	}
	b.pidGone(first)
	if err := os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "done", is(state.Done))
}

func TestBackRefusals(t *testing.T) {
	t.Parallel()
	b := newBench(t, toFix, map[string]string{"agents/fix": "true", "checks/ok": "true"})
	bob := b.as("github:bob", b.deps)
	back := func(d engine.Deps, card, reason, to string) func() error {
		return func() error { _, err := engine.Open(d).Back(ctx, card, reason, to); return err }
	}
	idle := b.untaken()
	b.refuses("a reason is required", back(b.deps, idle.ID, "  ", ""))

	stopped := b.untaken()
	if _, err := b.engine().Stop(ctx, stopped.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refuses("card "+stopped.ID+" is stopped: nothing to send back (use `move` for a stopped card)", back(b.deps, stopped.ID, "use X", ""))

	cancelled := b.untaken()
	if _, err := b.engine().Cancel(ctx, cancelled.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.refuses("card "+cancelled.ID+" is cancelled", back(b.deps, cancelled.ID, "use X", ""))

	b.refuses("step nope is not on the board", back(b.deps, idle.ID, "use X", "nope"))
	b.refuses("step validate has no agent to redo the work: use --to <step>", back(b.deps, idle.ID, "use X", "validate"))

	if _, err := b.engine().Assign(ctx, idle.ID, "ana", false); err != nil {
		t.Fatal(err)
	}
	b.refuses("the gate of step fix belongs to github:ana; you are github:bob", back(bob, idle.ID, "use X", ""))
	if files, _ := os.ReadDir(filepath.Join(b.root, ".berimbau", "runs", idle.ID, "feedback")); len(files) != 0 {
		t.Fatalf("refused backs left feedback files %v", files)
	}
}

func TestBackRunOfAnotherCheckoutIsNotSignalled(t *testing.T) {
	t.Parallel()
	b := newBench(t, sleeperBoard, map[string]string{"agents/sleeper": sleeper})
	other := b.checkout()
	c := b.until(b.newCard("").ID, "a running agent", agentRunning)
	b.waitFor("pids")
	pid := b.pids()[0]
	back, err := engine.Open(other).Back(ctx, c.ID, "use X", "")
	if err != nil {
		t.Fatal(err)
	}
	if back.Status != state.Idle || back.Feedback == nil {
		t.Fatalf("after back: %+v", back)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("the run of the other checkout was signalled from here: %v", err)
	}
	if err := os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b.pidGone(pid)
}

func TestWaiting(t *testing.T) {
	t.Parallel()
	b := newBench(t, toFix, map[string]string{"agents/fix": "true", "checks/ok": "true"})
	e := engine.Open(b.deps)
	if _, err := e.Waiting(ctx); err == nil || err.Error() != "no card waits for you: name one" {
		t.Fatalf("none waiting: %v", err)
	}
	first := b.untaken()
	if id, err := e.Waiting(ctx); err != nil || id != first.ID {
		t.Fatalf("one waiting: %q, %v", id, err)
	}
	second := b.untaken()
	_, err := e.Waiting(ctx)
	want := "2 cards wait for you (" + first.ID + ", " + second.ID + "): name one"
	alt := "2 cards wait for you (" + second.ID + ", " + first.ID + "): name one"
	if err == nil || (err.Error() != want && err.Error() != alt) {
		t.Fatalf("two waiting: %v", err)
	}
}

func TestApproveRefusalsWhenAnAgentNeedsAPerson(t *testing.T) {
	t.Parallel()
	b := newBench(t, asks, asksFiles)
	bob := b.as("github:bob", b.deps)
	c := b.until(b.newCard("").ID, "needs a person", needsAPerson)
	b.refuses("the gate of step ask belongs to github:ana; you are github:bob", approve(bob, c.ID))

	slow := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"hang\" }]\ntimeout = \"300ms\"\nmax_attempts = 1\n",
		map[string]string{"agents/hang": "sleep 30"})
	h := slow.until(slow.newCard("").ID, "attempts exhausted", is(state.AwaitingHuman))
	if h.Reason != engine.ReasonAttemptsExhausted {
		t.Fatalf("setup: %+v", h)
	}
	slow.refuses("card "+h.ID+" is awaiting_human (attempts_exhausted): there is no gate to approve", approve(slow.deps, h.ID))
}

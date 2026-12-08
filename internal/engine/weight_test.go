package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

func TestDecideWeighsRow14(t *testing.T) {
	weighs := func(w, running, wip int) func(*in) {
		return func(x *in) { x.lim.Weight, x.env.SlotsTaken, x.env.WIP = w, running, wip }
	}
	start := engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}
	tooHeavy := engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonTooHeavy,
		Detail: "step fix weighs 5, this machine holds 4 (wip in config.toml)"}
	decide(t, []row{
		{"fits exactly beside what runs", at(idleCard()).with(weighs(2, 2, 4)), start},
		{"one unit short", at(idleCard()).with(weighs(2, 3, 4)), engine.NoRoom{Short: true}},
		{"the whole machine", at(idleCard()).with(weighs(4, 0, 4)), start},
		{"too heavy, machine empty", at(idleCard()).with(weighs(5, 0, 4)), tooHeavy},
		{"too heavy, machine full", at(idleCard()).with(weighs(5, 4, 4)), tooHeavy},
	})

	exhausted := at(afterFailures(3)).with(weighs(5, 0, 4))
	got := engine.Decide(exhausted.card, exhausted.step, exhausted.lim, exhausted.facts, exhausted.env)
	if p, ok := got.(engine.Park); !ok || p.Reason != engine.ReasonAttemptsExhausted {
		t.Errorf("attempts exhausted and too heavy: %s, want the row 13 park", show(got))
	}

	untaken := idleCard()
	untaken.Consent = nil
	x := at(untaken).with(weighs(5, 0, 4))
	got = engine.Decide(x.card, x.step, x.lim, x.facts, x.env)
	if h, ok := got.(engine.Hold); !ok || h.Reason != engine.HoldNeedsTake {
		t.Errorf("too heavy and not taken: %s, want the needs_take hold", show(got))
	}
}

// TestAllOnesMatchesCountingCards: with every weight 1, row 14 is "running >= wip".
func TestAllOnesMatchesCountingCards(t *testing.T) {
	for _, w := range []int{0, 1} {
		for running := range 4 {
			for wip := 1; wip <= 3; wip++ {
				x := at(idleCard())
				x.lim.Weight, x.env.SlotsTaken, x.env.WIP = w, running, wip
				got := engine.Decide(x.card, x.step, x.lim, x.facts, x.env)
				if p, ok := got.(engine.Park); ok {
					t.Errorf("weight %d, running %d, wip %d: parked %s", w, running, wip, p.Reason)
				}
				if (got == engine.Action(engine.NoRoom{Short: true})) != (running >= wip) {
					t.Errorf("weight %d, running %d, wip %d: %s", w, running, wip, show(got))
				}
			}
		}
	}
}

// weighted is a bench with a workspace hook and one step of waiting agents per weight,
// named w<weight>, at the given wip.
func weighted(t *testing.T, wip int, weights ...int) *bench {
	t.Helper()
	toml := "workspace = \".berimbau/ws\"\n"
	for _, w := range weights {
		toml += fmt.Sprintf("[[step]]\nid = \"w%d\"\nweight = %d\nagents = [{ name = \"wait\" }]\n", w, w)
	}
	b := newBench(t, toml, map[string]string{"agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	b.deps.Config.WIP = wip
	return b
}

// cardIn is a taken card in step.
func (b *bench) cardIn(step string) string {
	b.t.Helper()
	c := b.newCard("")
	if c.Step != step {
		if _, err := b.engine().Move(ctx, c.ID, step, ""); err != nil {
			b.t.Fatal(err)
		}
	}
	return c.ID
}

func (b *bench) statuses(cards ...string) string {
	b.t.Helper()
	var out []string
	for _, id := range cards {
		out = append(out, string(b.view(id).Card.Status))
	}
	return strings.Join(out, " ")
}

func (b *bench) used() int {
	b.t.Helper()
	o, err := b.engine().Overview(ctx, false)
	if err != nil {
		b.t.Fatal(err)
	}
	return o.Used
}

func (b *bench) allDone(cards ...string) {
	b.t.Helper()
	write(b.t, filepath.Join(b.out, "go"), "")
	for _, id := range cards {
		b.until(id, "done", is(state.Done))
	}
}

func TestMixedWeightsShareCapacity(t *testing.T) {
	t.Parallel()
	b := weighted(t, 4, 1, 3)
	cards := []string{b.cardIn("w3"), b.cardIn("w3"), b.cardIn("w1")}
	b.tick()
	b.tick()
	if got := b.statuses(cards...); got != "running idle running" {
		t.Fatalf("heavy, heavy, light are %q, want the light one to fill the room the second heavy cannot", got)
	}
	b.allDone(cards...)
}

func TestTwoLightRunBesideOneHeavy(t *testing.T) {
	t.Parallel()
	b := weighted(t, 4, 1, 2)
	cards := []string{b.cardIn("w2"), b.cardIn("w1"), b.cardIn("w1"), b.cardIn("w1")}
	b.tick()
	b.tick()
	if got := b.statuses(cards...); got != "running running running idle" {
		t.Fatalf("cards are %q", got)
	}
	if n := b.used(); n != 4 {
		t.Fatalf("used %d, want 4", n)
	}
	b.allDone(cards...)
}

func TestTooHeavyParksAndMoveRunsItAfterWipGrows(t *testing.T) {
	t.Parallel()
	b := weighted(t, 1, 2)
	id := b.cardIn("w2")
	b.tick()
	v := b.view(id)
	if v.Card.Status != state.AwaitingHuman || v.Card.Reason != engine.ReasonTooHeavy || v.Card.Launches != 0 {
		t.Fatalf("card %s (%s), %d launches; want awaiting_human (too_heavy) and none", v.Card.Status, v.Card.Reason, v.Card.Launches)
	}
	b.tick()
	if again := b.view(id); len(again.Records) != len(v.Records) {
		t.Fatalf("a second tick added events: %v", kinds(again))
	}
	b.deps.Config.WIP = 2
	if _, err := b.engine().Move(ctx, id, "w2", ""); err != nil {
		t.Fatal(err)
	}
	b.tick()
	if got := b.view(id).Card; got.Status != state.Running {
		t.Fatalf("card %s (%s) after wip grew, want running", got.Status, got.Reason)
	}
	b.allDone(id)
}

const checkBoard = `workspace = ".berimbau/ws"
[[step]]
id = "build"
weight = 2
exit = [{ check = "slow" }]

[[step]]
id = "light"
agents = [{ name = "wait" }]
`

// heavyCheck is a bench at wip 2 whose first step is checks-only, of weight 2, with
// check as its check.
func heavyCheck(t *testing.T, check string) *bench {
	t.Helper()
	b := newBench(t, checkBoard, map[string]string{"checks/slow": check, "agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	b.deps.Config.WIP = 2
	return b
}

// untakenLight is a card in step light that nothing runs until it is taken. Its id is
// lower than those of cards made after it, so tick reaches it first.
func (b *bench) untakenLight() string {
	b.t.Helper()
	c, err := b.engine().New(ctx, "light", "")
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.engine().Move(ctx, c.ID, "light", ""); err != nil {
		b.t.Fatal(err)
	}
	return c.ID
}

func TestHeavyCheckJobTakesRoom(t *testing.T) {
	t.Parallel()
	b := heavyCheck(t, waiting)
	b.deps.Config.InlineWait = 0
	before := b.untakenLight()
	heavy := b.cardIn("build")
	after := b.cardIn("light")
	b.tick()
	if got := b.statuses(heavy, after); got != "idle idle" {
		t.Fatalf("heavy and the light card after it are %q, want the check job to take the room", got)
	}
	b.take(before)
	b.tick()
	if got := b.statuses(before, heavy, after); got != "idle idle idle" {
		t.Fatalf("cards are %q while the heavy check runs", got)
	}
	if n := b.used(); n != 2 {
		t.Fatalf("used %d, want 2", n)
	}
	b.allDone(heavy, before, after)
}

// TestHeavyCardWaitsInlineForItsOwnCheck: the job a heavy card started takes the whole
// wip, and the card still collects it in the same tick.
func TestHeavyCardWaitsInlineForItsOwnCheck(t *testing.T) {
	t.Parallel()
	b := heavyCheck(t, "sleep 0.3")
	id := b.cardIn("build")
	b.tick()
	if got := b.view(id).Card; got.Status != state.Done {
		t.Fatalf("card %s/%s after one tick, want done", got.Status, got.Phase)
	}
}

// TestDeadCheckJobKeepsRoom: a lost or dead job keeps the card's weight, as it keeps a
// weight-1 card's slot.
func TestDeadCheckJobKeepsRoom(t *testing.T) {
	t.Parallel()
	t.Run("lost", func(t *testing.T) {
		t.Parallel()
		b := heavyCheck(t, "true")
		id := b.cardIn("build")
		slot := b.view(id).Card.NextSlot()
		// a job directory with no spec.json: no supervisor can start
		if err := os.MkdirAll(filepath.Join(b.root, ".berimbau", "runs", id, "jobs", slot, "exit-0-0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if n := b.used(); n != 2 {
			t.Fatalf("used %d for a lost job, want 2", n)
		}
	})
	t.Run("supervisor died", func(t *testing.T) {
		t.Parallel()
		b := heavyCheck(t, waiting)
		b.deps.Config.InlineWait = 0
		light := b.untakenLight()
		heavy := b.cardIn("build")
		b.tick()
		slot := b.view(heavy).Card.NextSlot()
		dir := filepath.Join(b.root, ".berimbau", "runs", heavy, "jobs", slot, "exit-0-0")
		var p contract.Proc
		eventually(t, "the check's proc.json", func() bool {
			var err error
			p, err = contract.ReadProc(dir)
			return err == nil
		})
		if n := b.used(); n != 2 {
			t.Fatalf("used %d with the check alive, want 2", n)
		}
		syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
		proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
		eventually(t, "the supervisor to die", func() bool { return !proc.Alive(sys, p.Supervisor) })
		if n := b.used(); n != 2 {
			t.Fatalf("used %d with a dead supervisor, want 2", n)
		}
		b.take(light)
		b.tick() // the heavy card runs its dead check again
		if got := b.view(light).Card; got.Status != state.Idle {
			t.Fatalf("the light card is %s, want idle: the heavy card keeps its room for the rerun", got.Status)
		}
		write(t, filepath.Join(b.out, "go"), "")
		b.until(light, "done", is(state.Done))
		b.until(heavy, "settled", quiet)
	})
}

func TestOverviewCountsUsedWeight(t *testing.T) {
	t.Parallel()
	b := weighted(t, 4, 3)
	other := b.checkout()
	other.Config = b.deps.Config
	overview := func(e *engine.Engine, mine bool) engine.Overview {
		t.Helper()
		o, err := e.Overview(ctx, mine)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	if o := overview(b.engine(), false); o.Used != 0 || o.WIP != 4 || len(o.Cards) != 0 {
		t.Fatalf("empty board: %+v", o)
	}
	id := b.cardIn("w3")
	b.until(id, "a running agent", agentRunning)
	for _, mine := range []bool{false, true} {
		if o := overview(b.engine(), mine); o.Used != 3 || len(o.Cards) != 1 {
			t.Fatalf("mine=%v: used %d with %d cards, want 3 with 1", mine, o.Used, len(o.Cards))
		}
	}
	if o := overview(engine.Open(other), false); o.Used != 0 || len(o.Cards) != 1 {
		t.Fatalf("another checkout: used %d with %d cards, want 0 with 1", o.Used, len(o.Cards))
	}
	if o := overview(engine.Open(other), true); o.Used != 0 || len(o.Cards) != 0 {
		t.Fatalf("another checkout, mine: %+v", o)
	}
	b.allDone(id)
}

// TestOverviewMineCountsLeftOutCards: a card another checkout takes at the gate and
// approves is running on the run made here, so --mine leaves it out and still counts it.
func TestOverviewMineCountsLeftOutCards(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n[[step]]\nid = \"w3\"\nweight = 3\ngate = \"human\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	write(t, filepath.Join(b.out, "go"), "")
	b.deps.Config.WIP = 4
	other := b.checkout()
	id := b.cardIn("w3")
	b.until(id, "the gate", is(state.AwaitingHuman))
	if _, err := engine.Open(other).Take(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Approve(ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	o, err := b.engine().Overview(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if o.Used != 3 || len(o.Cards) != 0 {
		t.Fatalf("mine: used %d with %d cards, want 3 with 0", o.Used, len(o.Cards))
	}
}

// failFirstSupervisor makes the first supervisor b's ticks start exit having started
// nothing. The later ones are the real one.
func (b *bench) failFirstSupervisor() {
	b.deps.Supervisor = []string{"sh", "-c", `mkdir "$0" 2>/dev/null && exit 1; exec "$1" "$2"`,
		filepath.Join(b.out, "failed-once"), self}
}

// tickFailingOnly runs one tick and wants card, and no other, to have failed on its
// supervisor.
func (b *bench) tickFailingOnly(card string) {
	b.t.Helper()
	res, err := b.engine().Tick(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	var failed []string
	for _, c := range res.Cards {
		if c.Err == nil {
			continue
		}
		failed = append(failed, c.Card)
		if !strings.Contains(c.Err.Error(), "supervisor started nothing") {
			b.t.Errorf("card %s failed with %v, want its supervisor to start nothing", c.Card, c.Err)
		}
	}
	if !slices.Equal(failed, []string{card}) {
		b.t.Errorf("cards %v failed, want only %s", failed, card)
	}
}

func TestFailedLaunchKeepsItsSlot(t *testing.T) {
	t.Parallel()
	b := weighted(t, 1, 1)
	cards := []string{b.cardIn("w1"), b.cardIn("w1"), b.cardIn("w1")}
	b.failFirstSupervisor()
	b.tickFailingOnly(cards[0])
	if got := b.statuses(cards...); got != "running idle idle" {
		t.Errorf("cards are %q, want the failed launch to keep the only unit", got)
	}
	if n := b.used(); n != 1 {
		t.Errorf("used %d, want 1", n)
	}
	for _, id := range cards[1:] {
		if n := b.view(id).Card.Launches; n != 0 {
			t.Errorf("card %s has %d launches, want 0", id, n)
		}
	}
}

func TestFailedCheckStartKeepsItsSlot(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n[[step]]\nid = \"w1\"\nenter = [{ check = \"ok\" }]\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"checks/ok": "true", "agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	b.deps.Config.WIP = 1
	cards := []string{b.cardIn("w1"), b.cardIn("w1"), b.cardIn("w1")}
	b.failFirstSupervisor()
	b.tickFailingOnly(cards[0])
	for i, id := range cards {
		_, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", id, "jobs"))
		if has := err == nil; has != (i == 0) {
			t.Errorf("card %d has a job directory: %v, want only the first to", i+1, has)
		}
	}
	for _, id := range cards[1:] {
		if n := b.view(id).Card.Launches; n != 0 {
			t.Errorf("card %s has %d launches, want 0", id, n)
		}
	}
	if n := b.used(); n != 1 {
		t.Errorf("used %d, want 1", n)
	}
}

// TestStaleClaimGivesItsSlotBack: another checkout claims the first card just before
// this one does, so this one runs nothing for it and its unit is free for the next.
func TestStaleClaimGivesItsSlotBack(t *testing.T) {
	t.Parallel()
	b := weighted(t, 1, 1)
	other := b.checkout()
	first, second := b.cardIn("w1"), b.cardIn("w1")
	claimed := false
	b.hook = func(point string) {
		if point != "before claimed" || claimed {
			return
		}
		claimed = true
		e := engine.Open(other)
		if _, err := e.Take(ctx, first); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	res := b.tick()
	b.hook = nil
	const stale = "the claim was stale, so nothing was launched"
	if len(res.Cards) == 0 || res.Cards[0].Card != first || !slices.Contains(res.Cards[0].Acts, stale) {
		t.Errorf("tick = %+v, want a stale claim for the first card", res.Cards)
	}
	if got := b.statuses(first, second); got != "running running" {
		t.Errorf("cards are %q, want the second launched in the same tick", got)
	}
	if n := b.used(); n != 1 {
		t.Errorf("used %d here, want 1", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(second, "done", is(state.Done))
	eventually(t, "the other checkout to finish the first card", func() bool {
		if _, err := engine.Open(other).Tick(ctx); err != nil {
			t.Fatal(err)
		}
		return is(state.Done)(b.view(first).Card)
	})
}

// TestTooHeavyIsAnEdge: only a step that can outweigh a wip, which is at least 1,
// has the too_heavy edge.
func TestTooHeavyIsAnEdge(t *testing.T) {
	one, two := 1, 2
	b := &board.Board{Steps: []board.Step{{ID: "light", Next: "heavy"}, {ID: "heavy"}}}
	b.Steps[0].Weight, b.Steps[1].Weight = &one, &two
	var from []string
	for _, e := range engine.Transitions(b) {
		if e.On == engine.OnTooHeavy && e.To == engine.NodeHuman {
			from = append(from, e.From)
		}
	}
	if !slices.Equal(from, []string{"heavy"}) {
		t.Fatalf("too_heavy edges from %v, want only heavy", from)
	}
}

// TestOverviewDropsAHeldCheckingCard:a hold gives up the card's room, also while its
// check job still runs here: another checkout takes the card.
func TestOverviewDropsAHeldCheckingCard(t *testing.T) {
	t.Parallel()
	b := heavyCheck(t, waiting)
	b.deps.Config.InlineWait = 0
	other := b.checkout()
	id := b.cardIn("build")
	b.tick()
	if n := b.used(); n != 2 {
		t.Fatalf("used %d with the check running, want 2", n)
	}
	if _, err := engine.Open(other).Take(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := b.used(); n != 0 {
		t.Fatalf("used %d for a card taken elsewhere, want 0", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
}

package engine_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/state"
)

const fixFlow = "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\n"

// reflow pushes text as the upstream's board.toml and loads it into b's checkout, so
// the commands after the update read the board it fast-forwarded to.
func (b *bench) reflow(text string) {
	b.t.Helper()
	b.fake.Push(text)
	write(b.t, filepath.Join(b.root, ".berimbau", "board.toml"), text)
	brd, err := board.Load(b.root)
	if err != nil {
		b.t.Fatal(err)
	}
	b.deps.Board = brd
}

// stays updates b's checkout and fails unless the card is pinned, with why containing
// want, and got no event.
func (b *bench) stays(card, want string) {
	b.t.Helper()
	before := kinds(b.view(card))
	rep := b.activate(b.deps)
	if len(rep.Moved) != 0 || !slices.Equal(rep.Pinned, []string{card}) || !strings.Contains(rep.Why[card], want) {
		b.t.Fatalf("update: moved %v, pinned %v, why %q; want the card to stay, saying %q", rep.Moved, rep.Pinned, rep.Why[card], want)
	}
	if got := kinds(b.view(card)); !slices.Equal(got, before) {
		b.t.Fatalf("update wrote %v on a card it left", got[len(before):])
	}
}

func okBench(t *testing.T) *bench {
	t.Helper()
	return newBench(t, fixFlow, map[string]string{"agents/ok": `echo x >> "$OUT/ran"`})
}

func TestUpdateRepinsConsentedCard(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.deps.Config.Consent = "step" // the card keeps its own scope
	b.fake.Push(fixFlow + "# t2\n")
	rep := b.activate(b.deps)
	if !slices.Equal(rep.Moved, []string{c.ID}) || len(rep.Pinned) != 0 || len(rep.Why) != 0 {
		t.Fatalf("update: moved %v, pinned %v, why %v", rep.Moved, rep.Pinned, rep.Why)
	}
	v := b.view(c.ID)
	if !slices.Equal(kinds(v), []event.Kind{event.CardCreated, event.Taken, event.Taken}) || v.Hold != nil {
		t.Fatalf("events %v, hold %+v", kinds(v), v.Hold)
	}
	took := dataOf[event.TakenData](t, v, event.Taken)[1]
	if took != (event.TakenData{Scope: c.Consent.Scope, Flow: flowtest.FakeTree(fixFlow + "# t2\n"), Epoch: c.Epoch, Renew: true}) || took.Scope != "card" {
		t.Fatalf("the update's taken: %+v", took)
	}
	b.until(c.ID, "done", is(state.Done))
}

func TestUpdateLeavesCardOfARemovedStep(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.reflow("[[step]]\nid = \"other\"\nagents = [{ name = \"ok\" }]\n")
	b.stays(c.ID, "step fix is not on flow")
	b.tick()
	h := b.hold(c.ID)
	if h == nil || h.Reason != engine.HoldFlowChanged || !strings.Contains(h.Detail, "step fix is not on flow") ||
		!strings.Contains(h.Detail, "berimbau move "+c.ID) {
		t.Fatalf("hold %+v", h)
	}
}

func TestUpdateLeavesRunWhoseAgentIsGone(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		moves       bool
	}{{"renamed", "other", false}, {"unchanged", "ok", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The first run kills its supervisor, which leaves the card interrupted.
			b := newBench(t, fixFlow, map[string]string{
				"agents/ok": `if [ ! -f "$OUT/died" ]; then
  touch "$OUT/died"
  while [ ! -f "$OUT/die" ]; do sleep 0.02; done
  kill -9 "$PPID"
fi`,
				"agents/other": "true"})
			c := b.newCard("")
			b.until(c.ID, "running", agentRunning)
			// Hold the card before the run dies, so no tick resumes it.
			b.fake.SetDirty(true)
			write(t, filepath.Join(b.out, "die"), "")
			run := b.until(c.ID, "interrupted", func(c state.Card) bool { return c.Status == state.Interrupted }).LastRun
			b.fake.SetDirty(false)
			b.reflow("[[step]]\nid = \"fix\"\nagents = [{ name = \"" + tc.agent + "\" }]\n# t2\n")
			if tc.moves {
				if rep := b.activate(b.deps); !slices.Equal(rep.Moved, []string{c.ID}) {
					t.Fatalf("update: moved %v, why %v", rep.Moved, rep.Why)
				}
				b.until(c.ID, "done", is(state.Done))
				return
			}
			want := "step fix has no agent ok at entry 0 to resume run " + run.ID
			b.stays(c.ID, want)
			b.tick()
			if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldFlowChanged || !strings.Contains(h.Detail, want) {
				t.Fatalf("hold %+v", h)
			}
		})
	}
}

func TestUpdateLeavesAnotherOwnersCard(t *testing.T) {
	t.Parallel()
	owned := func(owner string) (*bench, state.Card) {
		text := "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\nowner = \"" + owner + "\"\n"
		b := newBench(t, text, map[string]string{"agents/ok": "true"})
		c := b.newCard("")
		b.fake.Push(text + "# t2\n")
		return b, c
	}
	b, c := owned("github:bo")
	b.stays(c.ID, "github:bo owns it")

	b, c = owned("github:ana")
	if rep := b.activate(b.deps); !slices.Equal(rep.Moved, []string{c.ID}) {
		t.Fatalf("the person's own card: moved %v, why %v", rep.Moved, rep.Why)
	}

	// No event holds a login with capitals, so the case of the person's own is asked of
	// the rule itself.
	c = b.view(c.ID).Card
	d := b.deps
	d.Actor.ID = "github:Ana"
	ff := engine.FlowFacts{Active: &state.FlowVersion{Tree: "t"}, Local: flow.Local{Tree: "t"}}
	if why := engine.MayNotMove(engine.Open(d), c, ff); why != "" {
		t.Fatalf("an owner differing in case only: %q", why)
	}
}

func TestUpdateLeavesStoppedCard(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	if _, err := b.engine().Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.fake.Push(fixFlow + "# t2\n")
	b.stays(c.ID, "it is stopped")
	if got := b.view(c.ID).Card.Status; got != state.Stopped {
		t.Fatalf("status %s", got)
	}
}

func TestUpdateLeavesCardTakenElsewhereAndUntaken(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	other := b.checkout()
	elsewhere, untaken, closed := b.untaken(), b.untaken(), b.newCard("")
	if _, err := engine.Open(other).Take(ctx, elsewhere.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := b.engine().Cancel(ctx, closed.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.fake.Push(fixFlow + "# t2\n")
	b.stays(elsewhere.ID, "in another checkout")
	if got := kinds(b.view(untaken.ID)); !slices.Equal(got, []event.Kind{event.CardCreated}) {
		t.Fatalf("the untaken card got %v", got)
	}
	if got := kinds(b.view(closed.ID)); got[len(got)-1] != event.Cancelled {
		t.Fatalf("the closed card got %v", got)
	}
}

func TestUpdateLeavesExpiredStepConsent(t *testing.T) {
	t.Parallel()
	b := newBench(t, twoSteps, map[string]string{"agents/ok": "true"})
	b.deps.Config.Consent = "step"
	c := b.newCard("")
	b.until(c.ID, "step build", func(c state.Card) bool { return c.Step == "build" && c.Status == state.Idle })
	b.fake.Push(twoSteps + "# t2\n")
	b.stays(c.ID, "for step build")
}

func TestUpdateTooOldMovesNothing(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.fake.Push("min_engine = \"9.0.0\"\n" + fixFlow)
	b.stays(c.ID, "board needs engine ≥ 9.0.0")
}

func TestUpdateOfAnUnreadableBoardPublishesAndMovesNothing(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.fake.Push("[[step]]\nid = 5\n")
	b.stays(c.ID, "cannot be read")
	if got := b.view(c.ID).Hold; got == nil || got.Reason != engine.HoldFlowChanged {
		t.Fatalf("hold %+v: the flow should be published", got)
	}
}

func TestUpdateTwiceMovesOnce(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.fake.Push(fixFlow + "# t2\n")
	b.activate(b.deps)
	before := b.pages()
	if rep := b.activate(b.deps); rep.Plan.Action != flow.None || len(rep.Moved) != 0 || b.pages() != before {
		t.Fatalf("the second update: %+v, %d new pages", rep, b.pages()-before)
	}
	if got := kinds(b.view(c.ID)); len(got) != 3 {
		t.Fatalf("events %v", got)
	}
}

func TestDeclinedUpdateMovesNothing(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.fake.Push(fixFlow + "# t2\n")
	before := b.pages()
	rep, err := b.engine().Update(ctx, func(engine.UpdateReport) (bool, error) { return false, nil })
	if err != nil || !rep.Declined || len(rep.Moved) != 0 || b.pages() != before || len(kinds(b.view(c.ID))) != 2 {
		t.Fatalf("declined: %+v, %v, %d new pages", rep, err, b.pages()-before)
	}
}

// A card another checkout cancels between update's read and its write ignores the
// take; update says so and moves the others.
func TestUpdateReportsAnIgnoredTakeAndGoesOn(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	other := b.checkout()
	first, second := b.newCard(""), b.newCard("")
	b.fake.Push(fixFlow + "# t2\n")
	e := b.engine()
	cancelled := false
	engine.SetHook(e, func(point string) {
		if point == "before update take" && !cancelled {
			cancelled = true
			if _, err := engine.Open(other).Cancel(ctx, first.ID, ""); err != nil {
				t.Error(err)
			}
		}
	})
	rep, err := e.Update(ctx, yes)
	if err != nil || !slices.Equal(rep.Moved, []string{second.ID}) || !slices.Equal(rep.Pinned, []string{first.ID}) ||
		!strings.Contains(rep.Why[first.ID], "the take was ignored") {
		t.Fatalf("update: %+v, %v", rep, err)
	}
}

// What another checkout writes between update's read and its write stands.
func TestUpdateDoesNotOverrideAWriteMadeWhileItRuns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(other *engine.Engine, card string) error
		why   string // "" = the card is on the new flow, so it is in neither list
	}{
		{"stop", func(e *engine.Engine, card string) error {
			_, err := e.Stop(ctx, card, "")
			return err
		}, "renewal: the card is stopped"},
		{"take", func(e *engine.Engine, card string) error {
			_, err := e.Take(ctx, card)
			return err
		}, ""},
		{"assign", func(e *engine.Engine, card string) error {
			_, err := e.Assign(ctx, card, "github:bo", false)
			return err
		}, "renewal: the card belongs to github:bo"},
		{"move", func(e *engine.Engine, card string) error {
			_, err := e.Move(ctx, card, "fix", "") // a new visit, so the step judged is gone
			return err
		}, "renewal: the card left that visit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := okBench(t)
			c := b.newCard("")
			b.fake.Push(fixFlow + "# t2\n")
			other := b.checkout() // cloned after the push: it may take on the new flow
			e := b.engine()
			var want state.Card
			engine.SetHook(e, func(point string) {
				if point != "before update take" {
					return
				}
				if err := tc.write(engine.Open(other), c.ID); err != nil {
					t.Error(err)
				}
				want = b.view(c.ID).Card
			})
			rep, err := e.Update(ctx, yes)
			var pinned []string
			if tc.why != "" {
				pinned = []string{c.ID}
			}
			if err != nil || len(rep.Moved) != 0 || !slices.Equal(rep.Pinned, pinned) || !strings.Contains(rep.Why[c.ID], tc.why) {
				t.Fatalf("update: %+v, %v", rep, err)
			}
			got := b.view(c.ID).Card
			if got.Status != want.Status || got.FlowPin != want.FlowPin || *got.Consent != *want.Consent {
				t.Fatalf("update overrode the %s: %s on %s, consent %+v", tc.name, got.Status, got.FlowPin, got.Consent)
			}
		})
	}
}

// A card left for its own reason is also told that the new flow cannot carry it.
func TestUpdateTellsAStoppedCardItsStepIsGone(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	if _, err := b.engine().Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.reflow("[[step]]\nid = \"other\"\nagents = [{ name = \"ok\" }]\n")
	if why := b.activate(b.deps).Why[c.ID]; !strings.Contains(why, "it is stopped") || !strings.Contains(why, "step fix is not on flow") ||
		!strings.Contains(why, "berimbau move "+c.ID) {
		t.Fatalf("why %q", why)
	}
}

func TestUpdateCrashBeforeRepinIsClearedByTake(t *testing.T) {
	t.Parallel()
	b := okBench(t)
	c := b.newCard("")
	b.fake.Push(fixFlow + "# t2\n")
	e := b.engine()
	engine.SetHook(e, func(point string) {
		if point == "before update take" {
			panic(crash(point))
		}
	})
	if !survive(func() { e.Update(ctx, yes) }) {
		t.Fatal("the update never reached the re-pin")
	}
	if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldFlowChanged {
		t.Fatalf("hold %+v", h)
	}
	b.take(c.ID)
	b.until(c.ID, "done", is(state.Done))
}

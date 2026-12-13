package engine_test

import (
	"cmp"
	"crypto/rand"
	"maps"
	"slices"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
)

// inbox is the inbox of the person and checkout d, as card → kinds.
func (b *bench) inbox(d engine.Deps) map[string][]string {
	b.t.Helper()
	items, err := engine.Open(d).Inbox(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	got := map[string][]string{}
	for i, it := range items {
		if i > 0 && it.Since > items[i-1].Since {
			b.t.Errorf("inbox not newest first by event id: %+v after %+v", it, items[i-1])
		}
		if it.Since == "" || it.At.IsZero() || it.Title == "" {
			b.t.Errorf("item without its card or the event that put it there: %+v", it)
		}
		got[it.Card] = append(got[it.Card], it.Kind)
	}
	return got
}

// park appends what tick writes when a card must wait: parked, as the engine.
func (b *bench) park(card, status, reason string) {
	b.t.Helper()
	c := b.view(card).Card
	l := &eventlog.Log{Pages: b.files, IDs: ids.New(), Clock: ids.System(), Engine: engine.Version, Flow: cmp.Or(c.FlowPin, "unversioned"),
		Actor: event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop"}}
	ev := l.NewEvent(card, c.Head, event.Parked, c.Step, nil, event.ParkedData{Status: status, Reason: reason}, nil)
	if err := l.Append(ctx, ev); err != nil {
		b.t.Fatal(err)
	}
}

func wantInbox(t *testing.T, who string, got, want map[string][]string) {
	t.Helper()
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%s's inbox = %v, want %v", who, got, want)
	}
}

// TestInboxKinds: one card per kind, seen by ana and by bob.
func TestInboxKinds(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)

	gate := b.until(b.newCard("").ID, "the gate", atGate) // ana owns the review gate

	held, failed, stopped := b.newCard(""), b.newCard(""), b.newCard("")
	b.park(held.ID, "awaiting_human", "attempts_exhausted")
	b.park(failed.ID, "failed", "attempts_exhausted")
	if _, err := b.engine().Stop(ctx, stopped.ID, ""); err != nil {
		t.Fatal(err)
	}

	untaken := b.untaken() // ana owns the review step, so a card nobody took is hers to take
	assigned := b.untaken()
	if _, err := engine.Open(b.deps).Assign(ctx, assigned.ID, "github:bob", false); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(bob).Assign(ctx, assigned.ID, "github:ana", false); err != nil {
		t.Fatal(err)
	}
	bobs := b.untaken()
	if _, err := engine.Open(b.deps).Assign(ctx, bobs.ID, "github:bob", false); err != nil {
		t.Fatal(err)
	}

	wantInbox(t, "ana", b.inbox(b.deps), map[string][]string{
		gate.ID:     {"gate"},
		held.ID:     {"held"},
		failed.ID:   {"failed"},
		stopped.ID:  {"stopped"},
		untaken.ID:  {"needs_take"},
		assigned.ID: {"assigned", "needs_take"},
	})
	// Bob owns none of ana's cards and took none: he sees only his own, which ana
	// assigned to him and nobody has taken.
	wantInbox(t, "bob", b.inbox(bob), map[string][]string{bobs.ID: {"assigned", "needs_take"}})

	// Acting on the card acknowledges the assignment.
	b.take(assigned.ID)
	if got := b.inbox(b.deps)[assigned.ID]; got != nil {
		t.Errorf("after ana's take, the assigned card is still in her inbox: %v", got)
	}
	if _, err := engine.Open(bob).Assign(ctx, bobs.ID, "github:bob", true); err != nil {
		t.Fatal(err)
	}
	if got := b.inbox(bob)[bobs.ID]; !slices.Equal(got, []string{"needs_take"}) {
		t.Errorf("after bob's own assign, his card is %v in his inbox, want only needs_take", got)
	}
}

// TestInboxOrdersByEventIDAcrossAClockStep: the wall clock steps back between a card's
// creation and an assignment to ana, so the assignment's At is earlier than the
// creation's. The inbox lists what happened last first, not what has the later At.
func TestInboxOrdersByEventIDAcrossAClockStep(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	clk := idstest.NewFakeClock(time.Now())
	b.deps.Clock, b.deps.IDs = clk, ids.NewGen(clk, rand.Reader)
	bob := b.as("github:bob", b.deps)

	c := b.untaken()
	clk.Advance(-10 * time.Second)
	if _, err := engine.Open(b.deps).Assign(ctx, c.ID, "github:bob", false); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(bob).Assign(ctx, c.ID, "github:ana", false); err != nil {
		t.Fatal(err)
	}

	items, err := engine.Open(b.deps).Inbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range items {
		kinds = append(kinds, it.Kind)
	}
	if !slices.Equal(kinds, []string{"assigned", "needs_take"}) {
		t.Fatalf("inbox kinds = %v, want [assigned needs_take]; items %+v", kinds, items)
	}
	if !items[0].At.WallClock().Before(items[1].At.WallClock()) {
		t.Fatalf("the clock did not step back: assigned at %s, needs_take at %s", items[0].At, items[1].At)
	}
}

// TestInboxGateWithoutOwnerIsEveryones: a gate nobody owns waits for anyone.
func TestInboxGateWithoutOwnerIsEveryones(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"review\"\nagents = [{ name = \"work\" }]\ngate = \"human\"\n", map[string]string{"agents/work": "true"})
	gate := b.until(b.newCard("").ID, "the gate", atGate)
	want := map[string][]string{gate.ID: {"gate"}}
	wantInbox(t, "ana", b.inbox(b.deps), want)
	wantInbox(t, "bob", b.inbox(b.as("github:bob", b.deps)), want)
}

// TestInboxBlockedOnlyWhereTaken: a checkout hold shows on the checkout that took the
// card, never on another one, even one held the same way.
func TestInboxBlockedOnlyWhereTaken(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	other := b.checkout()
	c := b.take(b.untaken().ID)

	b.fake.SetDirty(true)
	other.Repo.(*flowtest.Fake).SetDirty(true)
	items, err := engine.Open(b.deps).Inbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Kind != "blocked" || items[0].Card != c.ID || items[0].Reason != engine.HoldFlowDirty {
		t.Fatalf("the consenting checkout's inbox = %+v, want the card blocked by flow_dirty", items)
	}
	wantInbox(t, "ana in another checkout", b.inbox(other), map[string][]string{})

	b.fake.SetDirty(false)
	other.Repo.(*flowtest.Fake).SetDirty(false)
	b.fake.Push(gated + "# t2\n")
	b.activate(other)
	if got := b.inbox(b.deps)[c.ID]; !slices.Equal(got, []string{"blocked"}) {
		t.Fatalf("with an outdated flow: %v, want blocked", got)
	}
	// A plain pull leaves update nothing to do, so it moves no card.
	if err := b.deps.Repo.FastForward(ctx); err != nil {
		t.Fatal(err)
	}
	b.activate(b.deps)
	items, _ = engine.Open(b.deps).Inbox(ctx)
	if len(items) != 1 || items[0].Kind != "blocked" || items[0].Reason != engine.HoldFlowChanged {
		t.Fatalf("on a new active flow: %+v, want blocked by flow_changed", items)
	}
	b.take(c.ID)
	wantInbox(t, "ana after take", b.inbox(b.deps), map[string][]string{})
}

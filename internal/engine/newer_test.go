package engine_test

import (
	"slices"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

const newerMessage = "written by a newer berimbau: upgrade"

// fromTheFuture adds to card an event of a kind this engine does not know, after its
// head. page.Encode refuses such a kind, so a parked page is renamed and written
// straight to the store.
func (b *bench) fromTheFuture(card string) string {
	b.t.Helper()
	c := b.view(card).Card
	id := b.deps.IDs.New(c.Head)
	p, err := page.Encode(event.Event{ID: id, Card: card, Kind: event.Parked, Step: c.Step, TS: b.view(card).Records[0].TS,
		Actor: event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "desktop"}, Engine: "9.0.0", Flow: "unversioned",
		Data: []byte(`{"status":"failed","reason":"x"}`)})
	if err != nil {
		b.t.Fatal(err)
	}
	body := strings.Replace(p.Body, `"kind":"parked"`, `"kind":"from_the_future"`, 1)
	if body == p.Body {
		b.t.Fatalf("no kind to rename in %s", p.Body)
	}
	if err := b.files.Create(ctx, store.NewPage{Path: p.Path, Body: body, Kind: "berimbau.from_the_future",
		Abstract: p.Abstract, Tier: p.Tier, Tags: p.Tags, Pinned: p.Pinned}); err != nil {
		b.t.Fatal(err)
	}
	if got := b.view(card).Card.NewerEvent; got != id {
		b.t.Fatalf("NewerEvent = %q, want %s", got, id)
	}
	return id
}

// pages is how many pages the store holds for card.
func (b *bench) cardPages(card string) int {
	b.t.Helper()
	all, err := b.files.List(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	n := 0
	for _, s := range all {
		if strings.HasPrefix(s.Path, "cards/"+card+"/") {
			n++
		}
	}
	return n
}

func wantNewerHold(t *testing.T, where string, h *engine.Hold) {
	t.Helper()
	if h == nil || *h != (engine.Hold{Reason: engine.HoldNewerEngine, Detail: newerMessage}) {
		t.Errorf("%s: hold %+v, want newer_engine", where, h)
	}
}

func TestUnknownKindHoldsOnlyItsCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	held, other := b.newCard(""), b.newCard("")
	b.fromTheFuture(held.ID)
	before := b.cardPages(held.ID)

	res := b.tick()
	i := slices.IndexFunc(res.Cards, func(c engine.CardTick) bool { return c.Card == held.ID })
	if i < 0 || len(res.Cards[i].Acts) != 0 {
		t.Fatalf("tick = %+v, want the held card with a hold and no act", res.Cards)
	}
	wantNewerHold(t, "tick", res.Cards[i].Hold)
	wantNewerHold(t, "card", b.view(held.ID).Hold)
	views, err := b.engine().Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range views {
		if v.Card.ID == held.ID {
			wantNewerHold(t, "status", v.Hold)
		}
	}
	if !slices.Contains(kinds(b.view(other.ID)), event.Claimed) {
		t.Errorf("the other card did not advance in the same tick: %v", kinds(b.view(other.ID)))
	}
	b.until(other.ID, "done", is(state.Done))
	if n := b.cardPages(held.ID); n != before {
		t.Errorf("the held card went from %d pages to %d", before, n)
	}
}

func TestNewerCardRefusesPeopleCommands(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	c := b.until(b.newCard("").ID, "the gate", atGate)
	b.fromTheFuture(c.ID)
	before := b.cardPages(c.ID)
	e := engine.Open(b.deps)
	for name, command := range map[string]func() error{
		"take":    func() error { _, err := e.Take(ctx, c.ID); return err },
		"approve": func() error { _, err := e.Approve(ctx, c.ID, ""); return err },
		"back":    func() error { _, err := e.Back(ctx, c.ID, "redo", ""); return err },
		"move":    func() error { _, err := e.Move(ctx, c.ID, c.Step, ""); return err },
		"assign":  func() error { _, err := e.Assign(ctx, c.ID, "github:bob", false); return err },
		"stop":    func() error { _, err := e.Stop(ctx, c.ID, ""); return err },
		"cancel":  func() error { _, err := e.Cancel(ctx, c.ID, ""); return err },
	} {
		if err := command(); err == nil || err.Error() != "card "+c.ID+": "+newerMessage {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := b.cardPages(c.ID); n != before {
		t.Errorf("refused commands took the card from %d pages to %d", before, n)
	}
}

func TestAutoTakeAndUpdateSkipNewerCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	taken := b.newCard("")
	free := b.untaken()
	b.fromTheFuture(taken.ID)
	b.fromTheFuture(free.ID)
	takenPages, freePages := b.cardPages(taken.ID), b.cardPages(free.ID)

	if got, _ := autoTook(b.tick()); len(got) != 0 {
		t.Errorf("auto_take took %v", got)
	}
	// The new flow has no step "work": the reason must not add a move, which is refused.
	b.fake.Push("[[step]]\nid = \"other\"\n")
	rep := b.activate(b.deps)
	if !slices.Equal(rep.Pinned, []string{taken.ID}) || len(rep.Moved) != 0 || rep.Why[taken.ID] != newerMessage {
		t.Errorf("update: moved %v, pinned %v, why %q", rep.Moved, rep.Pinned, rep.Why)
	}
	if b.cardPages(taken.ID) != takenPages || b.cardPages(free.ID) != freePages {
		t.Errorf("pages: taken %d → %d, free %d → %d", takenPages, b.cardPages(taken.ID), freePages, b.cardPages(free.ID))
	}
}

func TestInboxNewerCardIsOnlyBlocked(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	c := b.until(b.newCard("").ID, "the gate", atGate)
	wantInbox(t, "ana before", b.inbox(b.deps), map[string][]string{c.ID: {"gate"}})
	newer := b.fromTheFuture(c.ID)
	items, err := engine.Open(b.deps).Inbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Kind != "blocked" || items[0].Reason != engine.HoldNewerEngine ||
		items[0].Detail != newerMessage || items[0].Since != newer || items[0].At.IsZero() {
		t.Errorf("ana's inbox = %+v, want one blocked item", items)
	}
	// Bob neither owns nor took it.
	wantInbox(t, "bob", b.inbox(b.as("github:bob", b.deps)), map[string][]string{})
}

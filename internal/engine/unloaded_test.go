package engine_test

import (
	"errors"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/engine"
)

// unloaded is b's checkout with a board.toml that did not load, and why.
func (b *bench) unloaded() (*engine.Engine, error) {
	cause := errors.New("board: toml: line 2: broken")
	d := b.deps
	d.Board, d.BoardErr = board.Unloaded(d.Root), cause
	return engine.Open(d), cause
}

// TestUnloadedBoardRefusesWrites: New, Move and Tick on a board that did not load return
// an error that wraps the cause, and the store gets no page.
func TestUnloadedBoardRefusesWrites(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	c := b.newCard("")
	e, cause := b.unloaded()
	count := func() int {
		l, err := b.files.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	pages := count()
	_, errNew := e.New(ctx, "another", "")
	_, errMove := e.Move(ctx, c.ID, "work", "")
	_, errTick := e.Tick(ctx)
	for name, err := range map[string]error{"New": errNew, "Move": errMove, "Tick": errTick} {
		if !errors.Is(err, cause) {
			t.Errorf("%s: err = %v, want one wrapping %v", name, err, cause)
		}
	}
	if got := count(); got != pages {
		t.Errorf("the store has %d pages, had %d: a refused write wrote", got, pages)
	}
}

// TestOverviewWithUnloadedBoardAndNewerEvent: Overview returns every card, the one with an
// event of a newer engine included, and does not panic.
func TestOverviewWithUnloadedBoardAndNewerEvent(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	held, other := b.newCard(""), b.newCard("")
	b.fromTheFuture(held.ID)
	e, _ := b.unloaded()
	o, err := e.Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Cards) != 2 {
		t.Fatalf("Overview lists %d cards, want %s and %s", len(o.Cards), held.ID, other.ID)
	}
}

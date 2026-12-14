package engine_test

import (
	"crypto/rand"
	"slices"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/state"
)

// process is an engine as one more `berimbau` process opens it: its own generator, so
// nothing this test process minted before bounds its ids.
func (p *project) process(clock *idstest.FakeClock) *engine.Engine {
	d := p.deps
	d.IDs, d.Clock = ids.NewGen(clock, rand.Reader), clock
	return engine.Open(d)
}

func add(t *testing.T, e *engine.Engine, title string) state.Card {
	t.Helper()
	c, err := e.New(ctx, title, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAddSortsAfterEarlierCardsWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	clock := idstest.NewFakeClock(time.Now())
	a := add(t, p.process(clock), "a")
	clock.Advance(-6 * time.Second)
	b := add(t, p.process(clock), "b")
	c := add(t, p.process(clock), "c")
	if a.ID >= b.ID || b.ID >= c.ID {
		t.Fatalf("ids %s, %s, %s are not in creation order", a.ID, b.ID, c.ID)
	}
	views, err := p.engine().Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range views {
		got = append(got, v.Card.Title)
	}
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("status lists %v", got)
	}
}

func TestAddSortsAfterLaterEventsOfAnOlderCard(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	clock := idstest.NewFakeClock(time.Now())
	a := add(t, p.process(clock), "a")
	clock.Advance(time.Minute)
	stopped, err := p.process(clock).Stop(ctx, a.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(-2 * time.Minute)
	if b := add(t, p.process(clock), "b"); b.ID <= stopped.Head {
		t.Fatalf("card %s sorts before the older card's head %s", b.ID, stopped.Head)
	}
}

func TestFirstFlowVersionSetSortsAfterTheCards(t *testing.T) {
	t.Parallel()
	p := newProject(t)
	clock := idstest.NewFakeClock(time.Now())
	c := add(t, p.process(clock), "a")
	if n := p.sets(t); n != 0 {
		t.Fatalf("the board already has %d events", n)
	}
	clock.Advance(-6 * time.Second)
	rep, err := p.process(clock).Update(ctx, yes)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Event <= c.ID {
		t.Fatalf("flow_version_set %q sorts before the card %s", rep.Event, c.ID)
	}
}

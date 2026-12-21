package engine_test

import (
	"reflect"
	"testing"

	"berimbau/internal/engine"
)

// TestPanelMatchesOverviewAndInbox: one snapshot gives what the two reads give.
func TestPanelMatchesOverviewAndInbox(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	gate := b.until(b.newCard("").ID, "the gate", atGate)
	held, done, running := b.newCard(""), b.newCard(""), b.newCard("")
	b.park(held.ID, "awaiting_human", "attempts_exhausted")
	if _, err := b.engine().Cancel(ctx, done.ID, ""); err != nil {
		t.Fatal(err)
	}
	untaken := b.untaken()

	e := engine.Open(b.deps)
	p, err := e.Panel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	overview, err := e.Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	inbox, err := e.Inbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	overview.Now = p.Overview.Now
	if !reflect.DeepEqual(p.Overview, overview) {
		t.Errorf("overview %+v\nwant %+v", p.Overview, overview)
	}
	if !reflect.DeepEqual(p.Inbox, inbox) {
		t.Errorf("inbox %+v\nwant %+v", p.Inbox, inbox)
	}
	listed := map[string]bool{}
	for _, it := range inbox {
		listed[it.Card] = true
		if len(p.Records[it.Card]) == 0 {
			t.Errorf("no records for the inbox card %s", it.Card)
		}
	}
	for _, id := range []string{gate.ID, held.ID, untaken.ID} {
		if !listed[id] {
			t.Errorf("card %s is not in the inbox %+v", id, inbox)
		}
	}
	if len(p.Records) != len(listed) || listed[done.ID] {
		t.Errorf("records of %d cards, inbox of %v (running card %s)", len(p.Records), listed, running.ID)
	}
}

func TestPanelEmptyBoard(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	p, err := engine.Open(b.deps).Panel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Overview.Cards) != 0 || len(p.Inbox) != 0 || len(p.Records) != 0 {
		t.Errorf("%+v", p)
	}
}

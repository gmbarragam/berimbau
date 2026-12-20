package state_test

import (
	"slices"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

func allow(b *hist, paths ...string) *hist {
	b.add(ev{kind: event.Allowed, data: event.AllowedData{Paths: paths}})
	return b
}

func wantAllowed(t *testing.T, c state.Card, want ...string) {
	t.Helper()
	if got := c.AllowedPaths(); !slices.Equal(got, want) {
		t.Errorf("allowed %v, want %v (warnings %v)", got, want, c.Warnings)
	}
}

func TestAllowedFoldAddsAndDeduplicates(t *testing.T) {
	b := newHist().created()
	allow(b, ".berimbau/c", ".berimbau/a")
	allow(b, ".berimbau/a", ".berimbau/b")
	wantAllowed(t, b.fold(), ".berimbau/a", ".berimbau/b", ".berimbau/c")
	if by := b.fold().Allowed[0].By; by == "" {
		t.Error("a grant names nobody")
	}
}

func TestAllowedEndsAtDoneAndCancel(t *testing.T) {
	for _, end := range []ev{
		{kind: event.CardDone, data: event.CardDoneData{}},
		{kind: event.Cancelled, data: event.CancelledData{}},
	} {
		b := newHist().created()
		allow(b, ".berimbau/a")
		b.add(end)
		wantAllowed(t, b.fold())
		allow(b, ".berimbau/b")
		wantAllowed(t, b.fold())
		b.add(ev{kind: event.Rejected, step: "build", data: event.RejectedData{Epoch: b.fold().Epoch, From: "build", To: "build"}})
		wantAllowed(t, b.fold())
	}
}

func TestAllowedOnlyFromAPerson(t *testing.T) {
	for _, kind := range []string{event.ActorAgent, event.ActorEngine} {
		b := newHist().created()
		b.add(ev{kind: event.Allowed, actor: event.Actor{Kind: kind, ID: "x", Machine: "box"},
			data: event.AllowedData{Paths: []string{".berimbau/a"}}})
		wantAllowed(t, b.fold())
	}
	b := newHist().created()
	allow(b, ".berimbau/a")
	b.h.Records[len(b.h.Records)-1].Author = "somebody-else"
	wantAllowed(t, b.fold())
}

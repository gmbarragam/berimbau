package state_test

import (
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

// withBase writes e, then sets the Base of the record just added.
func (b *hist) withBase(e ev, base string) *hist {
	b.add(e)
	b.h.Records[len(b.h.Records)-1].Base = base
	return b
}

func warned(c state.Card, kind event.Kind, part string) bool {
	for _, w := range c.Warnings {
		if strings.HasPrefix(w, "ignored "+string(kind)) && strings.Contains(w, part) {
			return true
		}
	}
	return false
}

func TestStaleStepEnteredIsIgnoredAfterAStop(t *testing.T) {
	b := newHist().created()
	read := b.fold().Base() // the engine reads the card here
	b.add(ev{kind: event.Stopped, data: event.StoppedData{}})
	b.withBase(ev{kind: event.StepEntered, step: "ship", data: event.StepEnteredData{From: "plan"}}, read)
	c := b.fold()
	is(t, c, state.Stopped, state.Held)
	if c.Step != "plan" || !warned(c, event.StepEntered, "decided on "+read) {
		t.Fatalf("step %q, warnings %q", c.Step, c.Warnings)
	}
}

func TestStaleCardDoneDoesNotCloseAStoppedCard(t *testing.T) {
	b := newHist().created()
	read := b.fold().Base()
	b.add(ev{kind: event.Stopped, data: event.StoppedData{}})
	b.withBase(ev{kind: event.CardDone, data: event.CardDoneData{}}, read)
	if c := b.fold(); c.Status != state.Stopped || !warned(c, event.CardDone, "decided on") {
		t.Fatalf("status %s, warnings %q", c.Status, c.Warnings)
	}
}

func TestClaimDecidedBeforeAMoveIsIgnoredAndItsSlotIsUsedUp(t *testing.T) {
	b := newHist().created()
	c0 := b.fold()
	read, slot := c0.Base(), c0.NextSlot()
	b.add(ev{kind: event.Moved, step: "plan", data: event.MovedData{From: "plan", To: "plan"}})
	b.withBase(claimedAt(slot, "01kbz7bbbbbbbbbbbbbbbbbbbb", nil), read)
	c := b.fold()
	if c.Active != nil || !warned(c, event.Claimed, "decided on") {
		t.Fatalf("active %v, warnings %q", c.Active, c.Warnings)
	}
}

func TestClaimDecidedBeforeACancelIsIgnored(t *testing.T) {
	b := newHist().created()
	c0 := b.fold()
	b.add(ev{kind: event.Cancelled, data: event.CancelledData{}})
	b.withBase(claimedAt(c0.NextSlot(), "01kbz7bbbbbbbbbbbbbbbbbbbb", nil), c0.Base())
	if c := b.fold(); c.Status != state.Cancelled || c.Active != nil {
		t.Fatalf("status %s, active %v", c.Status, c.Active)
	}
}

func TestEventWithoutBaseFoldsAsBefore(t *testing.T) {
	b := newHist().created()
	b.add(ev{kind: event.Stopped, data: event.StoppedData{}})
	b.add(ev{kind: event.StepEntered, step: "ship", data: event.StepEnteredData{From: "plan"}})
	if c := b.fold(); c.Step != "ship" || len(c.Warnings) != 0 {
		t.Fatalf("step %q, warnings %q: an event with no base is never stale", c.Step, c.Warnings)
	}
}

func TestPeopleEventsIgnoreBase(t *testing.T) {
	b := newHist().created()
	b.withBase(ev{kind: event.Stopped, data: event.StoppedData{}}, "0000000000000000")
	if c := b.fold(); c.Status != state.Stopped || len(c.Warnings) != 0 {
		t.Fatalf("status %s, warnings %q: a person's stop is never refused", c.Status, c.Warnings)
	}
}

func TestBaseOfTheCardAsReadIsAccepted(t *testing.T) {
	b := newHist().created()
	b.withBase(ev{kind: event.StepEntered, step: "ship", data: event.StepEnteredData{From: "plan"}}, b.fold().Base())
	if c := b.fold(); c.Step != "ship" || len(c.Warnings) != 0 {
		t.Fatalf("step %q, warnings %q", c.Step, c.Warnings)
	}
}

func TestBaseOfAnUnknownCardIsIgnored(t *testing.T) {
	for _, base := range []string{"ffffffffffffffff", "x"} {
		b := newHist().created()
		b.withBase(ev{kind: event.StepEntered, step: "ship", data: event.StepEnteredData{From: "plan"}}, base)
		if c := b.fold(); c.Step != "plan" || !warned(c, event.StepEntered, "decided on "+base) {
			t.Fatalf("base %q: step %q, warnings %q", base, c.Step, c.Warnings)
		}
	}
}

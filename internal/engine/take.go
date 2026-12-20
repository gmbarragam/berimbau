package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// Took is the card after take, with what the person should know about it.
type Took struct {
	Card  state.Card
	Notes []string
}

// Take records that this checkout runs the card, on the flow that is active now. It
// also un-stops the card, re-pins a card held flow_changed and
// moves a card from another checkout to this one. A card already taken here, on the
// active flow, gets no event. There is no owner rule: the owner decides gates, and
// whoever takes the card runs it.
func (e *Engine) Take(ctx context.Context, ref string) (Took, error) {
	var notes []string
	c, err := e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		if c.Status == state.Done {
			return event.Event{}, fmt.Errorf("card %s is %s", c.ID, c.Status)
		}
		h, err := l.LoadBoard(ctx)
		if err != nil {
			return event.Event{}, err
		}
		ff, err := e.flowFacts(ctx, h)
		if err != nil {
			return event.Event{}, err
		}
		if h := checkoutHold(ff); h != nil {
			return event.Event{}, errors.New(h.Detail)
		}
		here := e.d.Actor.Checkout
		valid, _ := c.ConsentFor(here)
		switch {
		case c.Active != nil && c.Active.Checkout != here:
			return event.Event{}, fmt.Errorf("card %s is running in checkout %s on %s: stop it there first",
				c.ID, c.Active.Checkout, c.Active.Machine)
		// Only this checkout's tick closes a run of this checkout: a stopped run of another
		// checkout, which may be gone, would else keep the card from being taken for good.
		case c.Status == state.Stopped && slices.ContainsFunc(c.Open, func(r state.Run) bool { return r.ID == c.StoppedRun && r.Checkout == here }):
			return event.Event{}, fmt.Errorf("run %s is still stopping: run `berimbau tick`, then take", c.StoppedRun)
		case valid && c.FlowPin == ff.Active.Tree && c.Status != state.Stopped:
			notes = append(notes, "already taken here")
			return event.Event{}, nil
		}
		// Only a free card is asked, afresh: a person who just installed the tool is
		// not told the old answer.
		if isFree(c, ff, here) {
			reasons, cannot, warning := e.askCanRun(c, true)
			if cannot {
				return event.Event{}, fmt.Errorf("card %s cannot run on this machine: %s", c.ID, reasons)
			}
			if warning != "" {
				notes = append(notes, "warning: "+warning)
			}
		}
		d := event.TakenData{Scope: e.d.Config.Consent, Flow: ff.Active.Tree, Epoch: c.Epoch}
		return l.NewEvent(c.ID, c.Head, event.Taken, c.Step, nil, d, nil), nil
	})
	if err != nil {
		return Took{}, err
	}
	if c.Status == state.AwaitingHuman || c.Status == state.Failed {
		notes = append(notes, fmt.Sprintf("card %s still waits: %s (%s)", c.ID, c.Status, c.Reason))
	}
	if owner := c.EffectiveOwner(); owner != "" && !state.SameLogin(owner, e.d.Actor.ID) {
		notes = append(notes, fmt.Sprintf("warning: %s decides the gates of card %s", owner, c.ID))
	}
	return Took{Card: c, Notes: notes}, nil
}

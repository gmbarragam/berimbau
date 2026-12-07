package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

// AutoTake is a card this tick took under auto_take (design §13.4).
type AutoTake struct {
	Title string
	First bool // the first one this checkout ever took, so the cost is said once
}

// autoNoticed is the file under runs/ that remembers the cost notice was given.
const autoNoticed = "auto-take-noticed"

// freeToTake reports whether auto_take may take c in checkout for identity: an idle
// card that only lacks a consent, on a checkout that could run it, which nobody else
// owns. It is pure, and does not ask about room.
func freeToTake(c state.Card, ff FlowFacts, identity, checkout string) bool {
	if c.Status != state.Idle || c.Phase == state.Closed || c.Active != nil {
		return false
	}
	// HoldFor reports needs_take before the holds about the checkout, so those are
	// asked separately.
	h := HoldFor(c, Env{Checkout: checkout, Flow: ff})
	if h == nil || h.Reason != HoldNeedsTake || checkoutHold(ff) != nil {
		return false
	}
	owner := c.EffectiveOwner()
	return owner == "" || state.SameLogin(owner, identity)
}

// autoTakes is freeToTake for this engine, with auto_take on.
func (e *Engine) autoTakes(c state.Card, ff FlowFacts) bool {
	return e.d.Config.AutoTake && freeToTake(c, ff, e.d.Actor.ID, e.d.Actor.Checkout)
}

// autoTake writes the consent to run c here and reports it in ct when the fold accepts
// it. The caller has checked autoTakes and the room. Another checkout may take the card
// between that fold and this append; the loser says nothing.
func (t *ticker) autoTake(ctx context.Context, ct *CardTick, c state.Card) error {
	// The tick's log writes as the engine, and the fold takes a consent from a person.
	l := t.e.writerOn(t.flow.Local)
	d := event.TakenData{Scope: t.e.d.Config.Consent, Flow: t.flow.Active.Tree, Epoch: c.Epoch, Auto: true}
	ev := l.NewEvent(c.ID, c.Head, event.Taken, c.Step, nil, d, nil)
	t.at("before auto take")
	if err := l.Append(ctx, ev); err != nil {
		return err
	}
	t.at("after auto take")
	after, err := t.fold(ctx, c.ID)
	if err != nil {
		return err
	}
	if valid, _ := after.ConsentFor(t.e.d.Actor.Checkout); !valid {
		return nil
	}
	title, _, _ := strings.Cut(after.Title, "\n")
	ct.AutoTook = &AutoTake{Title: title}
	f, err := os.OpenFile(filepath.Join(t.runs, autoNoticed), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err == nil {
		ct.AutoTook.First = true
		err = f.Close()
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		ct.warn("auto-take: the card is taken, but %v", err)
	}
	return nil
}

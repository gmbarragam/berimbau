package state_test

import (
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

func autoTake(by event.Actor, epoch string) ev {
	return ev{kind: event.Taken, actor: by, data: event.TakenData{Scope: "card", Flow: tree, Epoch: epoch, Auto: true}}
}

func TestFoldAutoTakenNeverSteals(t *testing.T) {
	b := newHist().created()
	b.add(take(ana, "ana", "card")(b, b.fold()))
	before := b.fold()
	b.add(autoTake(bob, before.Epoch))
	c := b.fold()
	if c.Consent == nil || c.Consent.Checkout != "aa" || c.Consent.Auto || !ignored(before, c) {
		t.Errorf("consent %+v, warnings %q; want ana's, and bob's auto take skipped", c.Consent, c.Warnings)
	}
}

func TestFoldAutoTakenIgnored(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func() *hist
		epoch string // "" is the card's own
	}{
		"stopped":        {func() *hist { return newHist().created().then(stopped) }, ""},
		"awaiting_human": {func() *hist { return newHist().created().atGate() }, ""},
		"done":           {func() *hist { return newHist().created().then(done) }, ""},
		"cancelled":      {func() *hist { return newHist().created().then(cancelled) }, ""},
		"stale epoch":    {func() *hist { return newHist().created() }, otherID},
	} {
		t.Run(name, func(t *testing.T) {
			b := tc.setup()
			before := b.fold()
			epoch := tc.epoch
			if epoch == "" {
				epoch = before.Epoch
			}
			b.add(autoTake(ana, epoch))
			if c := b.fold(); !ignored(before, c) {
				t.Errorf("the auto take changed the card:\n%+v\n%+v", before, c)
			}
		})
	}
}

func TestFoldTwoAutoTakensOneConsent(t *testing.T) {
	b := newHist().created()
	epoch := b.fold().Epoch
	b.add(autoTake(ana, epoch))
	first := b.fold()
	b.add(autoTake(bob, epoch))
	if c := b.fold(); !ignored(first, c) || c.Consent.Checkout != "aa" || !c.Consent.Auto {
		t.Errorf("consent %+v after the second checkout's take", c.Consent)
	}
	b.add(autoTake(ana, epoch))
	c := b.fold()
	if c.Status != state.Idle || c.Consent.Checkout != "aa" || c.Consent.Epoch != epoch || c.FlowPin != tree {
		t.Errorf("after a duplicate: %s, consent %+v, pin %q", c.Status, c.Consent, c.FlowPin)
	}
}

func TestFoldAutoConsentFollowsClaim(t *testing.T) {
	// bob's auto take folds first, ana's is ignored, and ana wins the claim.
	b := newHist().created()
	epoch := b.fold().Epoch
	b.add(autoTake(bob, epoch))
	b.add(autoTake(ana, epoch))
	b.in("aa").claim(nil)
	c := b.fold()
	if k := c.Consent; k == nil || !k.Auto || k.Checkout != "aa" || k.Machine != "box" || c.Active == nil {
		t.Errorf("consent %+v, want it moved to the claimer", k)
	}
	if valid, _ := c.ConsentFor("aa"); !valid {
		t.Error("the claim winner may not run the card")
	}

	// A person's take never moves.
	b = newHist().created()
	b.add(take(bob, "bob", "card")(b, b.fold()))
	b.in("aa").claim(nil)
	if k := b.fold().Consent; k == nil || k.Checkout != "bb" || k.By != "github:bob" {
		t.Errorf("consent %+v, want bob's manual take unmoved", k)
	}
}

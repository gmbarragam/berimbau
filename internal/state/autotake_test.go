package state_test

import (
	"strings"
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

func TestFoldAutoTakenRefusesAnothersCard(t *testing.T) {
	b := newHist().created()
	epoch := b.fold().Epoch
	b.add(assign(ana, "ana", "github:bob", "card")(b, b.fold()))
	before := b.fold()
	b.add(autoTake(ana, epoch))
	c := b.fold()
	if c.Consent != nil || !ignored(before, c) ||
		!strings.Contains(c.Warnings[len(c.Warnings)-1], "auto take: the card belongs to github:bob") {
		t.Errorf("consent %+v, warnings %q; want ana's auto take ignored", c.Consent, c.Warnings)
	}
	b.add(autoTake(bob, epoch))
	if c := b.fold(); c.Consent == nil || c.Consent.By != "github:bob" || !c.Consent.Auto {
		t.Errorf("consent %+v, want the owner's auto take", c.Consent)
	}

	b = newHist().created()
	b.add(assign(ana, "ana", "github:bob", "card")(b, b.fold()))
	b.add(take(ana, "ana", "card")(b, b.fold()))
	if c := b.fold(); c.Consent == nil || c.Consent.By != "github:ana" {
		t.Errorf("consent %+v, warnings %q; want ana's take by hand", c.Consent, c.Warnings)
	}
}

func createdBy(who event.Actor) *hist {
	b := newHist()
	b.add(ev{kind: event.CardCreated, actor: who, data: event.CardCreatedData{Step: "plan"}})
	return b
}

// A v0.2.0 log may hold an auto take of another person's unowned card: it replays.
func TestFoldAutoTakenUnownedByNonCreator(t *testing.T) {
	b := createdBy(ana)
	b.add(autoTake(bob, b.fold().Epoch))
	if c := b.fold(); c.Creator != ana.ID || c.Consent == nil || c.Consent.By != "github:bob" || len(c.Warnings) != 0 {
		t.Errorf("creator %q, consent %+v, warnings %q", c.Creator, c.Consent, c.Warnings)
	}
}

func TestFoldCreator(t *testing.T) {
	b := createdBy(ana)
	first := b.fold().Creator
	b.add(ev{kind: event.CardCreated, actor: bob, data: event.CardCreatedData{Step: "plan"}})
	c := b.fold()
	if first != ana.ID || c.Creator != first || len(c.Warnings) != 1 {
		t.Errorf("creator %q then %q, warnings %q; want %q both times", first, c.Creator, c.Warnings, ana.ID)
	}
}

// claimBy claims b's next slot from checkout, with the store's author.
func claimBy(b *hist, checkout, author string) {
	e := claimedAt(b.fold().NextSlot(), b.gen.New(b.head), nil)
	e.actor.Checkout, e.author = checkout, author
	b.add(e)
}

func TestFoldAutoConsentFollowsClaim(t *testing.T) {
	// bob's auto take folds first, ana's is ignored, and the claim comes from aa.
	for _, tc := range []struct{ name, author, by string }{
		{"root write", "", "github:bob"},
		{"same person keeps the take's spelling", "bob", "github:bob"},
		{"other person", "ana", "ana"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newHist().created()
			epoch := b.fold().Epoch
			b.add(autoTake(bob, epoch))
			b.add(autoTake(ana, epoch))
			claimBy(b, "aa", tc.author)
			c := b.fold()
			if k := c.Consent; k == nil || !k.Auto || k.Checkout != "aa" || k.Machine != "box" || k.By != tc.by || c.Active == nil {
				t.Errorf("consent %+v, want it moved to the claimer, by %q", k, tc.by)
			}
			if valid, _ := c.ConsentFor("aa"); !valid {
				t.Error("the claim winner may not run the card")
			}
		})
	}

	t.Run("claim from the consent's checkout", func(t *testing.T) {
		b := newHist().created()
		b.add(autoTake(bob, b.fold().Epoch))
		want := *b.fold().Consent
		claimBy(b, "bb", "ana")
		if c := b.fold(); c.Active == nil || *c.Consent != want {
			t.Errorf("consent %+v, want %+v unchanged", c.Consent, want)
		}
	})

	t.Run("a person's take never moves", func(t *testing.T) {
		b := newHist().created()
		b.add(take(bob, "bob", "card")(b, b.fold()))
		claimBy(b, "aa", "ana")
		if c := b.fold(); c.Active == nil || c.Consent == nil || c.Consent.Checkout != "bb" || c.Consent.By != "github:bob" {
			t.Errorf("consent %+v, want bob's manual take unmoved", c.Consent)
		}
	})
}

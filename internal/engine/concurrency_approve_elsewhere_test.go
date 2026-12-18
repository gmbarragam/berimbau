package engine_test

import (
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

func TestOkInAnotherCheckoutAfterTakeFinishesTheCard(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\nexit = [{ check = \"review\" }]\n"
	b := newBench(t, board, map[string]string{
		"agents/ask":    "exit 76",
		"checks/review": "exit 0",
	})
	other := b.checkout()

	c := b.newCard("")
	b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))

	if _, err := engine.Open(other).Take(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Approve(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}

	resB, err := engine.Open(other).Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resA := b.tick()
	vB, err := engine.Open(other).Card(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	ovA, err := b.engine().Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if vB.Card.Status != state.Done {
		t.Fatalf("status=%s phase=%s hold=%v mine=%v exit_passed=%v actsB=%v actsA=%v usedA=%d",
			vB.Card.Status, vB.Card.Phase, vB.Hold, vB.Mine, vB.Card.ExitPassed, resB.Cards, resA.Cards, ovA.Used)
	}
}

// Same scenario, but both checkouts tick five more times: the card must not stay stuck.
func TestOkInAnotherCheckoutAfterTakeDoesNotStayStuck(t *testing.T) {
	t.Parallel()
	board := "[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\nexit = [{ check = \"review\" }]\n"
	b := newBench(t, board, map[string]string{
		"agents/ask":    "exit 76",
		"checks/review": "exit 0",
	})
	other := b.checkout()
	c := b.newCard("")
	b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))
	if _, err := engine.Open(other).Take(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Approve(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := engine.Open(other).Tick(ctx); err != nil {
			t.Fatal(err)
		}
		b.tick()
		time.Sleep(200 * time.Millisecond)
	}
	vB, err := engine.Open(other).Card(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	ovA, err := b.engine().Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if vB.Card.Status != state.Done {
		t.Fatalf("after 5 ticks each: status=%s phase=%s hold=%v usedA=%d", vB.Card.Status, vB.Card.Phase, vB.Hold, ovA.Used)
	}
}

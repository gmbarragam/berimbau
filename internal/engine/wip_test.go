package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

// waiting is an agent that holds its card running until $OUT/go exists.
const waiting = `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`

// release lets every waiting agent of b end, also when the test fails first.
func release(t *testing.T, b *bench) {
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644) })
}

func runningCards(t *testing.T, b *bench, cards ...string) int {
	t.Helper()
	n := 0
	for _, id := range cards {
		if b.view(id).Card.Status == state.Running {
			n++
		}
	}
	return n
}

func TestOneCardRunsAtATimeWithoutAWorkspaceHook(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": waiting})
	release(t, b)
	first, second := b.newCard(""), b.newCard("")
	b.tick()
	b.tick()
	if n := runningCards(t, b, first.ID, second.ID); n != 1 {
		t.Fatalf("%d cards running, want 1", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(first.ID, "done", is(state.Done))
	b.until(second.ID, "done", is(state.Done))
}

func TestWIPLetsThatManyCardsRunAtOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, "workspace = \".berimbau/ws\"\n[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": waiting, "ws": "FAIL=\n" + wsHook})
	release(t, b)
	b.deps.Config.WIP = 2
	cards := []string{b.newCard("").ID, b.newCard("").ID, b.newCard("").ID}
	b.tick()
	b.tick()
	if n := runningCards(t, b, cards...); n != 2 {
		t.Fatalf("%d cards running, want wip = 2", n)
	}
	write(t, filepath.Join(b.out, "go"), "")
	for _, id := range cards {
		b.until(id, "done", is(state.Done))
	}
}

// TestARunInAnotherCheckoutTakesNoneOfThisOnesWIP: checkout A runs one card; B, with
// wip 1, still runs its own.
func TestARunInAnotherCheckoutTakesNoneOfThisOnesWIP(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n", map[string]string{"agents/wait": waiting})
	release(t, b)
	other := b.checkout()
	mine := b.newCard("")
	b.until(mine.ID, "a running agent", agentRunning)

	c, err := engine.Open(other).New(ctx, "theirs", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Take(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := b.view(c.ID).Card; !agentRunning(got) {
		t.Fatalf("checkout B's card is %s/%s while A runs another, want running", got.Status, got.Phase)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(mine.ID, "done", is(state.Done))
	for i := 0; i < 500 && b.view(c.ID).Card.Status != state.Done; i++ {
		if _, err := engine.Open(other).Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.view(c.ID).Card; got.Status != state.Done {
		t.Fatalf("checkout B's card is %s", got.Status)
	}
}

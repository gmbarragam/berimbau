package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// countedPages counts the reads a pass makes of the store.
type countedPages struct {
	store.Pages
	mu                   sync.Mutex
	list, latest, firsts int
}

func (c *countedPages) count(n *int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*n++
}

func (c *countedPages) List(ctx context.Context) ([]store.Summary, error) {
	c.count(&c.list)
	return c.Pages.List(ctx)
}

func (c *countedPages) Latest(ctx context.Context, path string) (store.Version, error) {
	c.count(&c.latest)
	return c.Pages.Latest(ctx, path)
}

func (c *countedPages) First(ctx context.Context, path string) (store.Version, error) {
	c.count(&c.firsts)
	return c.Pages.First(ctx, path)
}

const oneSlowStep = "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\n"

// idleBoard is a board where one card's agent runs and the others have nothing to do:
// idle without room, not taken, or ended. Each of those has moves events behind it.
func idleBoard(t *testing.T, others, moves int) *bench {
	t.Helper()
	b := newBench(t, oneSlowStep, map[string]string{"agents/wait": waiting})
	release(t, b)
	running := b.newCard("").ID
	b.until(running, "a running agent", agentRunning)
	e := engine.Open(b.deps)
	for i := range others {
		c, err := e.New(ctx, "card "+strconv.Itoa(i), "")
		if err != nil {
			t.Fatal(err)
		}
		for range moves {
			if _, err := e.Move(ctx, c.ID, "work", "again"); err != nil {
				t.Fatal(err)
			}
		}
		switch i % 3 {
		case 0:
			b.take(c.ID)
		case 1:
			if _, err := e.Cancel(ctx, c.ID, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	return b
}

// TestTickListsTheBoardOnceForAnyNumberOfCards: what a tick with no work reads does not
// grow with cards × pages.
func TestTickListsTheBoardOnceForAnyNumberOfCards(t *testing.T) {
	t.Parallel()
	for _, cards := range []int{1, 30} {
		b := idleBoard(t, cards-1, 8)
		rows, err := b.files.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if cards > 1 && len(rows) < 200 {
			t.Fatalf("only %d event pages", len(rows))
		}
		counted := &countedPages{Pages: b.files}
		b.deps.Pages = counted
		b.tick()
		t.Logf("%d cards, %d event pages: a tick made %d List and %d Latest calls", cards, len(rows), counted.list, counted.latest)
		if counted.list != 1 {
			t.Errorf("%d cards: a tick listed the board %d times, want 1", cards, counted.list)
		}
		if counted.latest > len(rows) {
			t.Errorf("%d cards: a tick read %d pages of %d", cards, counted.latest, len(rows))
		}
	}
}

func TestOverviewListsTheBoardOnce(t *testing.T) {
	t.Parallel()
	b := idleBoard(t, 6, 1)
	counted := &countedPages{Pages: b.files}
	b.deps.Pages = counted
	o, err := b.engine().Overview(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Cards) != 7 || counted.list != 1 {
		t.Fatalf("Overview of %d cards listed the board %d times, want 7 cards and 1", len(o.Cards), counted.list)
	}
}

// TestTickRereadsACardBeforeItWrites: another checkout cancels a card between the
// tick's snapshot and the card's turn.
func TestTickRereadsACardBeforeItWrites(t *testing.T) {
	t.Parallel()
	b := newBench(t, oneSlowStep, map[string]string{"agents/wait": waiting})
	release(t, b)
	other := b.checkout()
	id := b.newCard("").ID
	cancelled := false
	b.hook = func(point string) {
		if point == "after snapshot" {
			cancelled = true
			if _, err := engine.Open(other).Cancel(ctx, id, ""); err != nil {
				t.Error(err)
			}
		}
	}
	res := b.tick()
	if !cancelled {
		t.Fatal("the tick never reached the point after its snapshot")
	}
	if got := kinds(b.view(id)); slices.Contains(got, event.Claimed) {
		t.Fatalf("a cancelled card was claimed: %v", got)
	}
	for _, c := range res.Cards {
		if len(c.Acts) > 0 {
			t.Fatalf("the tick acted on a cancelled card: %v", c.Acts)
		}
	}
}

// TestTickSeesWhatACommandWroteDuringACheckWait: while the tick waits for one card's
// exit check, before the later cards' turns, a command stops one of them and takes
// another. The tick starts the taken one and not the stopped one.
func TestTickSeesWhatACommandWroteDuringACheckWait(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\nexit = [{ check = \"slow\" }]\n",
		map[string]string{"agents/wait": waiting, "checks/slow": slowCheck})
	release(t, b)
	b.deps.Config.WIP = 5
	b.deps.LockWait = time.Second
	first := b.newCard("").ID
	b.until(first, "a running agent", agentRunning)
	run := b.view(first).Card.Active.ID
	write(t, filepath.Join(b.out, "go"), "")
	eventually(t, "the agent's exit.json", func() bool {
		_, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", first, run, contract.ExitFile))
		return err == nil
	})
	stopped := b.newCard("").ID
	e := engine.Open(b.deps)
	untaken, err := e.New(ctx, "taken during the wait", "")
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	b.hook = func(point string) {
		if point == "check wait" {
			once.Do(func() {
				if _, err := e.Stop(ctx, stopped, "during the wait"); err != nil {
					t.Error(err)
				}
				b.take(untaken.ID)
				write(t, filepath.Join(b.out, "check"), "")
			})
		}
	}
	b.tick()
	if n := b.checkResults(first); n != 1 {
		t.Fatalf("%d check results on the first card, want 1", n)
	}
	if got := kinds(b.view(stopped)); slices.Contains(got, event.Claimed) {
		t.Errorf("the stopped card was launched: %v", got)
	}
	if got := b.view(untaken.ID).Card; got.Status == state.Idle {
		t.Errorf("the card taken during the wait was not started: %s/%s", got.Status, got.Phase)
	}
}

// failingList fails the next List once fail is set.
type failingList struct {
	store.Pages
	fail atomic.Bool
}

func (f *failingList) List(ctx context.Context) ([]store.Summary, error) {
	if f.fail.CompareAndSwap(true, false) {
		return nil, errors.New("the list failed")
	}
	return f.Pages.List(ctx)
}

// TestTickDropsItsFoldsWhenTheReadAfterACheckWaitFails: a command takes a later card
// during a check wait, and the read that follows the wait fails. The tick reads that card
// again and starts it instead of deciding from the fold made before the wait.
func TestTickDropsItsFoldsWhenTheReadAfterACheckWaitFails(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\nexit = [{ check = \"slow\" }]\n",
		map[string]string{"agents/wait": waiting, "checks/slow": slowCheck})
	release(t, b)
	b.deps.Config.WIP = 5
	b.deps.LockWait = time.Second
	first := b.newCard("").ID
	b.until(first, "a running agent", agentRunning)
	run := b.view(first).Card.Active.ID
	write(t, filepath.Join(b.out, "go"), "")
	eventually(t, "the agent's exit.json", func() bool {
		_, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", first, run, contract.ExitFile))
		return err == nil
	})
	e := engine.Open(b.deps)
	untaken, err := e.New(ctx, "taken during the wait", "")
	if err != nil {
		t.Fatal(err)
	}
	pages := &failingList{Pages: b.files}
	b.deps.Pages = pages
	var once sync.Once
	b.hook = func(point string) {
		if point == "check wait" {
			once.Do(func() {
				b.take(untaken.ID)
				pages.fail.Store(true)
				write(t, filepath.Join(b.out, "check"), "")
			})
		}
	}
	// Not b.tick: the card that waited reports the failed read.
	if _, err := b.engine().Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if pages.fail.Load() {
		t.Fatal("the read after the check wait never happened")
	}
	if got := b.view(untaken.ID).Card; got.Status == state.Idle {
		t.Errorf("the card taken during the wait was not started: %s/%s", got.Status, got.Phase)
	}
}

// TestTickActsAsFarWithSnapshot: reading a card again before it writes takes none of
// its turn's MaxActs.
func TestTickActsAsFarWithSnapshot(t *testing.T) {
	t.Parallel()
	// Steps with no agent and no check: every act is one advance.
	var chain strings.Builder
	for i := range engine.MaxActs + 4 {
		fmt.Fprintf(&chain, "[[step]]\nid = \"s%d\"\n", i)
		if i < engine.MaxActs+3 {
			fmt.Fprintf(&chain, "next = \"s%d\"\n", i+1)
		}
	}
	b := newBench(t, chain.String(), nil)
	b.newCard("")
	res := b.tick()
	if len(res.Cards) != 1 || !res.Cards[0].CutShort || len(res.Cards[0].Acts) != engine.MaxActs {
		t.Fatalf("first tick = %+v, want one card cut short after %d acts", res.Cards, engine.MaxActs)
	}
}

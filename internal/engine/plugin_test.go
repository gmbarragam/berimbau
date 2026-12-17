package engine_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore/filestoretest"
)

const keyedSteps = "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\n"

func keyBench(t *testing.T) *bench {
	t.Helper()
	return newBench(t, keyedSteps, map[string]string{"agents/ok": "true"})
}

// keyed is `add --key` through e; it fails the test on an error.
func (b *bench) keyed(e *engine.Engine, title, key string) (state.Card, bool) {
	b.t.Helper()
	c, existed, err := e.NewKeyed(ctx, title, "", "", key)
	if err != nil {
		b.t.Fatal(err)
	}
	return c, existed
}

// cards is every card of the store.
func (b *bench) cards() []state.Card {
	b.t.Helper()
	hs, err := (&eventlog.Log{Pages: b.files}).LoadAll(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	var out []state.Card
	for _, h := range hs {
		out = append(out, state.Fold(h))
	}
	return out
}

func (b *bench) reserved(key string) event.Event {
	b.t.Helper()
	e, found, err := (&eventlog.Log{Pages: b.files}).Reserved(ctx, key)
	if err != nil || !found {
		b.t.Fatalf("reservation of %q: found %v, %v", key, found, err)
	}
	return e
}

func TestAddKeyTwiceMakesOneCard(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	first, existed := b.keyed(b.engine(), "first words", "p:1")
	if existed || first.Key != "p:1" {
		t.Fatalf("first add: existed %v, key %q", existed, first.Key)
	}
	again, existed := b.keyed(b.engine(), "other words", "p:1")
	if !existed || again.ID != first.ID || again.Title != "first words" || len(b.cards()) != 1 {
		t.Fatalf("second add: existed %v, %s %q, %d cards", existed, again.ID, again.Title, len(b.cards()))
	}
	// A key is found before the new card's words are judged.
	if c, existed, err := b.engine().NewKeyed(ctx, " ", "", "gone-from-repos", "p:1"); err != nil || !existed || c.ID != first.ID {
		t.Fatalf("with no title and an unknown repository: %v %v %v", c.ID, existed, err)
	}
}

func TestAddKeyReturnsCardInAnyStatus(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	cancelled, _ := b.keyed(b.engine(), "a", "p:cancelled")
	if _, err := b.engine().Cancel(ctx, cancelled.ID, ""); err != nil {
		t.Fatal(err)
	}
	stopped, _ := b.keyed(b.engine(), "a", "p:stopped")
	if _, err := b.engine().Stop(ctx, stopped.ID, ""); err != nil {
		t.Fatal(err)
	}
	done, _ := b.keyed(b.engine(), "a", "p:done")
	b.take(done.ID)
	b.until(done.ID, "done", func(c state.Card) bool { return c.Status == state.Done })

	for key, want := range map[string]state.Status{"p:cancelled": state.Cancelled, "p:stopped": state.Stopped, "p:done": state.Done} {
		before := b.pages()
		c, existed := b.keyed(b.engine(), "again", key)
		if !existed || c.Status != want || b.pages() != before {
			t.Errorf("%s: existed %v, status %s, %d new pages", key, existed, c.Status, b.pages()-before)
		}
	}
	if n := len(b.cards()); n != 3 {
		t.Errorf("%d cards, want 3", n)
	}
}

// faulty fails one Create of an event page, before or after it lands.
type faulty struct {
	store.Pages
	prefix string
	lands  bool
	armed  atomic.Bool
}

func (f *faulty) Create(ctx context.Context, p store.NewPage) error {
	if !strings.HasPrefix(p.Path, f.prefix) || !f.armed.CompareAndSwap(true, false) {
		return f.Pages.Create(ctx, p)
	}
	if f.lands {
		if err := f.Pages.Create(ctx, p); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: connection lost", store.ErrUnavailable)
}

func TestAddKeyAfterAFailedCall(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		prefix          string
		lands           bool
		cards, reserved int // after the failed call
	}{
		"caller died before the append": {prefix: "cards/", cards: 0, reserved: 1},
		"caller died after the append":  {prefix: "cards/", lands: true, cards: 1, reserved: 1},
		"store down at the reservation": {prefix: "keys/"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := keyBench(t)
			f := &faulty{Pages: b.files, prefix: tc.prefix, lands: tc.lands}
			f.armed.Store(true)
			b.deps.Pages = f
			if _, _, err := b.engine().NewKeyed(ctx, "first words", "the body", "", "p:1"); !errors.Is(err, store.ErrUnavailable) {
				t.Fatalf("error = %v, want the store's", err)
			}
			if n := len(b.cards()); n != tc.cards {
				t.Fatalf("%d cards after the failed call, want %d", n, tc.cards)
			}
			id := ""
			if tc.reserved == 1 {
				id = b.reserved("p:1").ID
			}
			c, existed := b.keyed(b.engine(), "other words", "p:1")
			title := "other words"
			if tc.reserved == 1 {
				title = "first words"
				if c.ID != id || c.Body != "the body" {
					t.Errorf("card %s body %q, want the reserved %s", c.ID, c.Body, id)
				}
			}
			if existed != (tc.reserved == 1) || c.Title != title || len(b.cards()) != 1 {
				t.Errorf("retry: existed %v, title %q, %d cards", existed, c.Title, len(b.cards()))
			}
		})
	}
}

// Both checkouts look for the key before either reserves it: only the store can make
// the card one. The ai-memory store runs the same race in scripts/verify (plugin-seams).
func TestAddKeyConcurrentOneCard(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	other := b.checkout()
	for i := range 10 {
		key := fmt.Sprintf("p:%d", i)
		var both sync.WaitGroup
		both.Add(2)
		engines := []*engine.Engine{engine.Open(b.deps), engine.Open(other)}
		got := make([]string, len(engines))
		made := atomic.Int32{}
		var wg sync.WaitGroup
		for n, e := range engines {
			engine.SetHook(e, func(point string) {
				if point == "before reserve" {
					both.Done()
					both.Wait()
				}
			})
			wg.Go(func() {
				c, existed, err := e.NewKeyed(ctx, fmt.Sprintf("words of %d", n), "", "", key)
				if err != nil {
					t.Error(err)
				}
				if !existed {
					made.Add(1)
				}
				got[n] = c.ID
			})
		}
		wg.Wait()
		if got[0] != got[1] || made.Load() != 1 || len(b.cards()) != i+1 {
			t.Fatalf("%s: ids %v, %d made it, %d cards, want %d", key, got, made.Load(), len(b.cards()), i+1)
		}
	}
}

func TestAddKeyFoundWithoutReservationPage(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	first, _ := b.keyed(b.engine(), "a", "p:1")
	// copy-store moves the cards and not keys/.
	if err := os.RemoveAll(filepath.Join(b.files.Root, "pages", "keys")); err != nil {
		t.Fatal(err)
	}
	c, existed := b.keyed(b.engine(), "b", "p:1")
	if !existed || c.ID != first.ID || len(b.cards()) != 1 {
		t.Fatalf("existed %v, %s, %d cards", existed, c.ID, len(b.cards()))
	}
}

func TestAddKeyTamperedReservationRefuses(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	b.keyed(b.engine(), "a", "p:1")
	if err := os.RemoveAll(filepath.Join(b.files.Root, "pages", "cards")); err != nil {
		t.Fatal(err)
	}
	if err := (&filestoretest.Store{Store: b.files}).Overwrite(page.KeyPath("p:1"), "not an event"); err != nil {
		t.Fatal(err)
	}
	b.refuses(`eventlog: key "p:1": `+page.KeyPath("p:1")+" was rewritten: no card is made under it", func() error {
		_, _, err := b.engine().NewKeyed(ctx, "b", "", "", "p:1")
		return err
	})
}

func TestAddKeyValidation(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	for name, key := range map[string]string{
		"empty": "", "blank": "  ", "newline": "a\nb", "control": "a\tb", "201 bytes": strings.Repeat("k", 201),
		"not UTF-8": "a\xffb", "a secret": "ghp_" + strings.Repeat("a1B2", 9),
	} {
		before := b.pages()
		if _, _, err := b.engine().NewKeyed(ctx, "a", "", "", key); err == nil || b.pages() != before {
			t.Errorf("%s: error %v, %d pages written", name, err, b.pages()-before)
		}
	}
	for _, key := range []string{strings.Repeat("k", 200), "github:owner/repo#12", "Case", "case", "a key with spaces"} {
		if c, existed := b.keyed(b.engine(), "a", key); existed || c.Key != key {
			t.Errorf("%q: existed %v, key %q", key, existed, c.Key)
		}
	}
}

func TestAddDistinctKeysAndNoKey(t *testing.T) {
	t.Parallel()
	b := keyBench(t)
	for range 2 {
		if _, err := b.engine().New(ctx, "a", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(b.files.Root, "pages", "keys")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("add without a key left keys/: %v", err)
	}
	b.keyed(b.engine(), "a", "p:1")
	b.keyed(b.engine(), "a", "p:2")
	if n := len(b.cards()); n != 4 {
		t.Errorf("%d cards, want 4", n)
	}
}

// runFiles is every file under the checkout's run directories.
func (b *bench) runFiles() []string {
	b.t.Helper()
	var out []string
	_ = filepath.WalkDir(filepath.Join(b.root, ".berimbau", "runs"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	return out
}

func TestAnsweredByGrantsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.deps)
	c := b.until(b.newCard("").ID, "the gate", atGate)
	want := "the gate of step review belongs to github:ana; you are github:bob"
	before := b.runFiles()
	b.refuses(want, func() error {
		_, err := engine.Open(bob).ApproveAnswered(ctx, c.ID, "", "github:ana")
		return err
	})
	b.refuses(want, func() error {
		_, err := engine.Open(bob).BackAnswered(ctx, c.ID, "again", "", "github:ana")
		return err
	})
	if after := b.runFiles(); !slices.Equal(before, after) {
		t.Errorf("a refused command left files: %v, then %v", before, after)
	}
}

func TestAnsweredByReachesTheFoldAndTheNotifier(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	desk := b.notifier("desk", event.Approved, event.Rejected)
	desk.Self = true
	b.deps.Config.Notifiers = append(b.deps.Config.Notifiers, desk)
	b.pass(b.deps)
	c := b.until(b.newCard("").ID, "the gate", atGate)

	back, err := b.engine().BackAnswered(ctx, c.ID, "again", "", "stranger")
	if err != nil {
		t.Fatal(err)
	}
	if s := back.SentBack; s == nil || s.By != "github:ana" || s.AnsweredBy != "stranger" || s.From != "review" || s.To != "review" {
		t.Fatalf("sent back %+v", s)
	}
	b.pass(b.deps)
	b.until(c.ID, "the gate again", atGate)
	ok, err := b.engine().ApproveAnswered(ctx, c.ID, "", "stranger")
	if err != nil {
		t.Fatal(err)
	}
	if a := ok.Approvals; len(a) != 1 || a[0].By != "github:ana" || a[0].AnsweredBy != "stranger" {
		t.Fatalf("approvals %+v", a)
	}
	b.pass(b.deps)

	got := b.got("desk")
	if len(got) != 2 {
		t.Fatalf("desk got %+v", got)
	}
	for _, d := range got {
		if d.Event.Actor.ID != "github:ana" || !strings.Contains(string(d.Event.Data), `"answered_by":"stranger"`) {
			t.Errorf("%s: actor %s, data %s", d.Event.Kind, d.Event.Actor.ID, d.Event.Data)
		}
	}
}

func TestAnsweredByValidationAndAbsentCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	c := b.until(b.newCard("").ID, "the gate", atGate)
	before := b.runFiles()
	for _, name := range []string{" ", "a\nb", strings.Repeat("n", 201)} {
		n := b.pages()
		_, okErr := b.engine().ApproveAnswered(ctx, c.ID, "", name)
		_, backErr := b.engine().BackAnswered(ctx, c.ID, "again", "", name)
		if okErr == nil || backErr == nil || b.pages() != n || !slices.Equal(before, b.runFiles()) {
			t.Errorf("%q: ok %v, back %v, %d pages", name, okErr, backErr, b.pages()-n)
		}
	}
	b.refuses(`no card "zzz"`, func() error {
		_, err := b.engine().ApproveAnswered(ctx, "zzz", "", "x")
		return err
	})
}

package engine_test

import (
	"context"
	"sync"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/store"
)

// scopeCounted is a file store that counts what a read opens: a List opens every
// directory and page; a scoped read, the ones under its prefix; Latest and First, a page.
type scopeCounted struct {
	store.Pages
	mu                              sync.Mutex
	lists, dirs, pages, namesCalled int
	under                           []string // the prefixes ListUnder was asked for
}

func (c *scopeCounted) add(n *int, by int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*n += by
}

func (c *scopeCounted) List(ctx context.Context) ([]store.Summary, error) {
	rows, err := c.Pages.List(ctx)
	c.add(&c.lists, 1)
	c.add(&c.pages, len(rows))
	return rows, err
}

func (c *scopeCounted) ListUnder(ctx context.Context, prefix string) ([]store.Summary, error) {
	sc, _ := store.ScopeOf(c.Pages)
	rows, err := sc.ListUnder(ctx, prefix)
	c.add(&c.dirs, 1)
	c.add(&c.pages, len(rows))
	c.mu.Lock()
	c.under = append(c.under, prefix)
	c.mu.Unlock()
	return rows, err
}

func (c *scopeCounted) Names(ctx context.Context, prefix string) ([]string, error) {
	sc, _ := store.ScopeOf(c.Pages)
	c.add(&c.namesCalled, 1)
	c.add(&c.dirs, 1)
	return sc.Names(ctx, prefix)
}

func (c *scopeCounted) Latest(ctx context.Context, path string) (store.Version, error) {
	c.add(&c.pages, 1)
	return c.Pages.Latest(ctx, path)
}

func (c *scopeCounted) First(ctx context.Context, path string) (store.Version, error) {
	c.add(&c.pages, 1)
	return c.Pages.First(ctx, path)
}

// TestCardOpensSameFilesAtAnySize: Card on a board of 50 cards and on one of 200 lists
// no page of the store, and opens the same directories and pages.
func TestCardOpensSameFilesAtAnySize(t *testing.T) {
	t.Parallel()
	read := func(n int) *scopeCounted {
		b := newBench(t, oneSlowStep, map[string]string{"agents/wait": waiting})
		var last string
		for i := range n {
			c, err := engine.Open(b.deps).New(ctx, "card "+string(rune('a'+i%26)), "")
			if err != nil {
				t.Fatal(err)
			}
			last = c.ID
		}
		counted := &scopeCounted{Pages: b.files}
		b.deps.Pages = counted
		v, err := b.engine().Card(ctx, last)
		if err != nil || v.Card.ID != last {
			t.Fatalf("Card(%s) = %s, %v", last, v.Card.ID, err)
		}
		return counted
	}
	small, large := read(50), read(200)
	if small.lists != 0 || large.lists != 0 {
		t.Errorf("List calls: %d and %d, want none", small.lists, large.lists)
	}
	if small.dirs != large.dirs || small.pages != large.pages || small.namesCalled != 1 {
		t.Errorf("50 cards opened %d directories and %d pages, 200 cards %d and %d: want equal",
			small.dirs, small.pages, large.dirs, large.pages)
	}
}

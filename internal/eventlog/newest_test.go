package eventlog_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore/filestoretest"
)

func TestNewestReadsIdsFromPaths(t *testing.T) {
	// id(n) sorts by n. The bodies are junk: Newest reads none.
	id := func(n int) string { return fmt.Sprintf("01%024d", n) }
	const slot = "zz-slot"
	foreign := []string{
		"board/notes.md",
		"board/events/zzz.md",
		"board/events/01ARZ3NDEKTSV4RRFFQ69G5FAV.md", // uppercase
		"cards/zzz/events/zzz.md",
		"cards/zzz/claims/" + id(99) + ".md", // a claim's name is a slot, even one like an id
		"cards/zzz/notes/" + id(99) + ".md",
		"notes/" + id(99) + ".md",
	}
	for _, tc := range []struct {
		name  string
		paths []string
		want  string
	}{
		{"empty store", nil, ""},
		{"the older card has the latest event", []string{
			page.EventPath(id(1), id(1)), page.EventPath(id(2), id(2)), page.EventPath(id(1), id(3)),
		}, id(3)},
		{"a board event newer than every card", []string{
			page.EventPath(id(1), id(1)), page.EventPath(id(2), id(2)), page.BoardEventPath(id(4)),
		}, id(4)},
		{"a claim page", []string{page.EventPath(id(1), id(1)), page.ClaimPath(id(1), slot)}, id(1)},
		{"a card with only a claim page", []string{page.EventPath(id(1), id(1)), page.ClaimPath(id(2), slot)}, id(2)},
		{"foreign paths alone", foreign, ""},
		{"foreign paths among real ones", append([]string{page.EventPath(id(1), id(1))}, foreign...), id(1)},
		{"a foreign card with a real event id", []string{page.EventPath("zzz", id(5))}, id(5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alice, _ := people(t)
			for _, p := range tc.paths {
				must(t, alice.Create(ctx, store.NewPage{Path: p, Body: "junk"}))
			}
			got, err := (&eventlog.Log{Pages: alice}).Newest(ctx)
			must(t, err)
			if got != tc.want {
				t.Fatalf("Newest = %q, want %q", got, tc.want)
			}
		})
	}
}

// countedScope counts what Newest lists.
type countedScope struct {
	store.Pages
	store.Scoper
	lists, under int
}

func (c *countedScope) List(ctx context.Context) ([]store.Summary, error) {
	c.lists++
	return c.Pages.List(ctx)
}

func (c *countedScope) ListUnder(ctx context.Context, prefix string) ([]store.Summary, error) {
	c.under++
	return c.Scoper.ListUnder(ctx, prefix)
}

// emptyDir is the directory of path with no page in it, as a create that died leaves.
func emptyDir(t *testing.T, s *filestoretest.Store, path string) {
	t.Helper()
	dir, err := s.PageDir(path)
	must(t, err)
	must(t, os.MkdirAll(dir, 0o755))
}

// TestNewestScopedMatchesFullList: the names give the id the full List gives, also where
// a name is of a page that is gone or of a directory that holds none.
func TestNewestScopedMatchesFullList(t *testing.T) {
	id := func(n int) string { return fmt.Sprintf("01%024d", n) }
	for _, tc := range []struct {
		name string
		do   func(t *testing.T, s *filestoretest.Store)
		want string
	}{
		{"as written", func(*testing.T, *filestoretest.Store) {}, id(50)},
		{"the newest page is deleted", func(t *testing.T, s *filestoretest.Store) {
			must(t, s.Delete(page.EventPath(id(2), id(50))))
		}, id(50)}, // the local copy still shows it
		{"a newer card directory with no page", func(t *testing.T, s *filestoretest.Store) {
			emptyDir(t, s, "cards/"+id(90)+"/events")
		}, id(50)},
		{"a newer event directory with no version", func(t *testing.T, s *filestoretest.Store) {
			emptyDir(t, s, page.EventPath(id(1), id(91)))
		}, id(50)},
		{"a newer board event", func(t *testing.T, s *filestoretest.Store) {
			must(t, s.Create(ctx, store.NewPage{Path: page.BoardEventPath(id(60)), Body: "junk"}))
		}, id(60)},
		{"a newer card with only a claim", func(t *testing.T, s *filestoretest.Store) {
			must(t, s.Create(ctx, store.NewPage{Path: page.ClaimPath(id(70), "slot"), Body: "junk"}))
		}, id(70)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alice, _ := people(t)
			pages := store.Cached(alice, t.TempDir())
			for _, p := range []string{page.EventPath(id(1), id(1)), page.EventPath(id(2), id(2)), page.EventPath(id(2), id(50)), page.EventPath(id(3), id(3))} {
				must(t, alice.Create(ctx, store.NewPage{Path: p, Body: "junk"}))
				if _, err := pages.Latest(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			tc.do(t, alice)
			full, err := (&eventlog.Log{Pages: unscoped{pages}}).Newest(ctx)
			must(t, err)
			sc, ok := store.ScopeOf(pages)
			if !ok {
				t.Fatal("the cached store has no Scoper")
			}
			c := &countedScope{Pages: pages, Scoper: sc}
			got, err := (&eventlog.Log{Pages: c}).Newest(ctx)
			must(t, err)
			if got != full || got != tc.want {
				t.Errorf("Newest = %q, the full List gives %q, want %q", got, full, tc.want)
			}
			// The board, the newest card, and at most the one empty directory before it.
			if c.lists != 0 || c.under > 3 {
				t.Errorf("%d full Lists and %d partial ones, want 0 and at most 3", c.lists, c.under)
			}
		})
	}
}

type unlistable struct{ store.Pages }

func (unlistable) List(context.Context) ([]store.Summary, error) { return nil, store.ErrUnavailable }

func TestNewestReturnsTheListError(t *testing.T) {
	got, err := (&eventlog.Log{Pages: unlistable{}}).Newest(ctx)
	if got != "" || !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("Newest = %q, %v", got, err)
	}
}

package store_test

import (
	"slices"
	"testing"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

func mustCreate(t *testing.T, s store.Pages, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := s.Create(ctx, store.NewPage{Path: p, Body: "# x\n"}); err != nil {
			t.Fatal(err)
		}
	}
}

func scoper(t *testing.T, p store.Pages) store.Scoper {
	t.Helper()
	sc, ok := store.ScopeOf(p)
	if !ok {
		t.Fatalf("%T has no Scoper", p)
	}
	return sc
}

func TestCachedListUnderShowsGone(t *testing.T) {
	alice, _ := stores(t)
	c := store.Cached(alice, t.TempDir())
	mustCreate(t, c, "cards/a/events/1.md", "cards/b/events/2.md", "board/events/3.md")
	for _, p := range []string{"cards/a/events/1.md", "cards/b/events/2.md", "board/events/3.md"} {
		load(t, c, p)
	}
	if err := alice.Delete("cards/a/events/1.md"); err != nil {
		t.Fatal(err)
	}
	if err := alice.Delete("cards/b/events/2.md"); err != nil {
		t.Fatal(err)
	}
	rows, err := scoper(t, c).ListUnder(ctx, "cards/a/")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Path != "cards/a/events/1.md" || !rows[0].Gone {
		t.Fatalf("rows = %+v, want the gone page of card a only", rows)
	}
	if v, err := c.Latest(ctx, "cards/a/events/1.md"); err != nil || v.Supersedes == "" {
		t.Fatalf("a gone page is served from the cache with Supersedes: %+v, %v", v, err)
	}
	board, err := scoper(t, c).ListUnder(ctx, "board/")
	if err != nil || len(board) != 1 || board[0].Gone {
		t.Fatalf("board rows = %+v, err = %v", board, err)
	}
}

func TestCachedNamesUnion(t *testing.T) {
	alice, _ := stores(t)
	c := store.Cached(alice, t.TempDir())
	mustCreate(t, c, "cards/a/events/1.md", "cards/b/events/2.md")
	load(t, c, "cards/a/events/1.md")
	if err := alice.Delete("cards/a/events/1.md"); err != nil {
		t.Fatal(err)
	}
	mustCreate(t, c, "cards/c/events/3.md")
	names, err := scoper(t, c).Names(ctx, "cards/")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(names); got != 3 || names[0] != "a" || names[1] != "b" || names[2] != "c" {
		t.Fatalf("names = %v, want [a b c] once each", names)
	}
}

// TestCachedNamesShowsGonePages: a page is a name under its parent, and stays one when
// it is gone from the store.
func TestCachedNamesShowsGonePages(t *testing.T) {
	alice, _ := stores(t)
	c := store.Cached(alice, t.TempDir())
	mustCreate(t, c, "cards/a/events/1.md", "cards/a/claims/s.md", "cards/a/events/2.md")
	for _, p := range []string{"cards/a/events/1.md", "cards/a/claims/s.md", "cards/a/events/2.md"} {
		load(t, c, p)
	}
	for _, p := range []string{"cards/a/events/1.md", "cards/a/claims/s.md"} {
		if err := alice.Delete(p); err != nil {
			t.Fatal(err)
		}
	}
	for prefix, want := range map[string][]string{"cards/a/events/": {"1.md", "2.md"}, "cards/a/claims/": {"s.md"}} {
		names, err := scoper(t, c).Names(ctx, prefix)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(names, want) {
			t.Errorf("Names(%s) = %v, want %v once each", prefix, names, want)
		}
	}
}

func TestCachedWithoutScoperHidesIt(t *testing.T) {
	alice, _ := stores(t)
	inner := &counting{Pages: alice} // embeds Pages: no Scoper
	if _, ok := store.ScopeOf(inner); ok {
		t.Fatal("the test inner has a Scoper")
	}
	if _, ok := store.ScopeOf(store.Cached(inner, t.TempDir())); ok {
		t.Fatal("Cached over a store without Scoper offers one")
	}
	if _, ok := store.ScopeOf(store.Cached(alice, t.TempDir())); !ok {
		t.Fatal("Cached over a Scoper hides it")
	}
}

type stampOnly struct {
	store.Pages
	store.Stamper
}
type scopeOnly struct {
	store.Pages
	store.Scoper
}
type both struct {
	store.Pages
	store.Stamper
	store.Scoper
}

func TestForwardKeepsBoth(t *testing.T) {
	alice, _ := stores(t)
	fs := alice.Store
	plain := &counting{Pages: alice}
	cases := []struct {
		name         string
		inner        store.Pages
		stamp, scope bool
	}{
		{"neither", plain, false, false},
		{"stamp", stampOnly{plain, fs}, true, false},
		{"scope", scopeOnly{plain, fs}, false, true},
		{"both", both{plain, fs, fs}, true, true},
	}
	for _, c := range cases {
		out := store.Forward(plain, c.inner)
		_, st, _ := store.StampOf(ctx, out)
		_, sc := store.ScopeOf(out)
		_, isStamper := out.(store.Stamper)
		if isStamper != c.stamp || sc != c.scope {
			t.Errorf("%s: Stamper %v Scoper %v (stamp ok %v), want %v %v", c.name, isStamper, sc, st, c.stamp, c.scope)
		}
	}
	var _ store.Scoper = (*filestore.Store)(nil)
}

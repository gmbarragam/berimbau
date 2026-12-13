package store_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/filestore/filestoretest"
)

var ctx = context.Background()

type counting struct {
	store.Pages
	latest atomic.Int32
}

func (c *counting) Latest(ctx context.Context, path string) (store.Version, error) {
	c.latest.Add(1)
	return c.Pages.Latest(ctx, path)
}

// stores returns two people's file stores on one root, with a clock that moves a
// second per write so every version has its own UpdatedAt.
func stores(t *testing.T) (alice, bob *filestoretest.Store) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Second)
		return now
	}
	root := t.TempDir()
	alice = &filestoretest.Store{Store: &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: "alice", Now: clock}}
	bob = &filestoretest.Store{Store: &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: "bob", Now: clock}}
	return alice, bob
}

func load(t *testing.T, s store.Pages, path string) store.Version {
	t.Helper()
	if _, err := s.List(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := s.Latest(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCachedHitAvoidsLatest(t *testing.T) {
	alice, _ := stores(t)
	inner := &counting{Pages: alice}
	dir := t.TempDir()
	if err := alice.Create(ctx, store.NewPage{Path: "p.md", Body: "# P\n"}); err != nil {
		t.Fatal(err)
	}
	want := load(t, store.Cached(inner, dir), "p.md")
	for _, c := range []store.Pages{store.Cached(inner, dir), store.Cached(inner, dir)} {
		if got := load(t, c, "p.md"); got != want {
			t.Errorf("cached = %+v, want %+v", got, want)
		}
	}
	if n := inner.latest.Load(); n != 1 {
		t.Errorf("inner Latest called %d times, want 1", n)
	}
}

func TestCachedKeepsTheFirstVersion(t *testing.T) {
	for name, tamper := range map[string]func(alice, bob *filestoretest.Store) error{
		"overwrite": func(_, bob *filestoretest.Store) error { return bob.Overwrite("p.md", "# P\n\nforged\n") },
		"delete and recreate": func(_, bob *filestoretest.Store) error {
			if err := bob.Delete("p.md"); err != nil {
				return err
			}
			return bob.Create(ctx, store.NewPage{Path: "p.md", Body: "# P\n\nforged\n"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			alice, bob := stores(t)
			dir := t.TempDir()
			if err := alice.Create(ctx, store.NewPage{Path: "p.md", Body: "# P\n\noriginal\n"}); err != nil {
				t.Fatal(err)
			}
			seen := store.Cached(alice, dir)
			original := load(t, seen, "p.md")
			if err := tamper(alice, bob); err != nil {
				t.Fatal(err)
			}
			for who, c := range map[string]store.Pages{"same": seen, "second on the dir": store.Cached(alice, dir)} {
				v := load(t, c, "p.md")
				if v.Supersedes == "" || v.Body != original.Body || v.Author != "alice" {
					t.Errorf("%s: Latest = %+v, want the original marked as superseded", who, v)
				}
				first, err := c.First(ctx, "p.md")
				if err != nil || first != original {
					t.Errorf("%s: First = %+v, %v, want %+v", who, first, err, original)
				}
			}
		})
	}
}

func TestCachedKeepsADeletedPage(t *testing.T) {
	alice, bob := stores(t)
	dir := t.TempDir()
	for _, p := range []string{"a.md", "b.md"} {
		if err := alice.Create(ctx, store.NewPage{Path: p, Body: "# " + p + "\n"}); err != nil {
			t.Fatal(err)
		}
	}
	c := store.Cached(alice, dir)
	original := load(t, c, "a.md")
	if err := bob.Delete("a.md"); err != nil {
		t.Fatal(err)
	}
	rows, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Path)
	}
	if !slices.Equal(got, []string{"a.md", "b.md"}) {
		t.Errorf("List = %v, want the deleted page kept", got)
	}
	v, err := c.Latest(ctx, "a.md")
	if err != nil || v.Supersedes == "" || v.Body != original.Body {
		t.Errorf("Latest = %+v, %v, want the original marked as superseded", v, err)
	}
}

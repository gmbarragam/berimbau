package filestore_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

func mtimes(t *testing.T, root string, at time.Time) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return os.Chtimes(path, at, at)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, s *filestore.Store, path string) {
	t.Helper()
	if err := s.Create(context.Background(), store.NewPage{Path: path, Body: "# x\n"}); err != nil {
		t.Fatal(err)
	}
}

// stamp lists s and then reads its stamp.
func stamp(t *testing.T, s *filestore.Store) (string, bool) {
	t.Helper()
	if _, err := s.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	v, ok, err := s.Stamp(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// quiet is a store with one page, last touched an hour ago.
func quiet(t *testing.T) *filestore.Store {
	t.Helper()
	s := &filestore.Store{Root: t.TempDir()}
	create(t, s, "cards/a/events/one.md")
	mtimes(t, s.Root, time.Now().Add(-time.Hour))
	return s
}

func TestStampStandsWhileNothingChanges(t *testing.T) {
	s := quiet(t)
	a, okA := stamp(t, s)
	b, okB := stamp(t, s)
	if !okA || !okB || a != b {
		t.Errorf("stamps of a quiet store: %q %v, %q %v", a, okA, b, okB)
	}
}

func TestStampMovesOnCreate(t *testing.T) {
	s := quiet(t)
	other := &filestore.Store{Root: s.Root} // another process
	before, _ := stamp(t, s)
	for _, path := range []string{"cards/a/events/two.md", "cards/a/events/three.md"} {
		create(t, other, path)
		after, ok, err := s.Stamp(context.Background())
		if err != nil || ok && after == before {
			t.Errorf("after %s the stamp is %q, trusted %v, %v", path, after, ok, err)
		}
		before, _ = stamp(t, s)
	}
}

func TestStampIsNotTrustedWhileFresh(t *testing.T) {
	s := quiet(t)
	create(t, s, "cards/a/events/two.md")
	if _, ok := stamp(t, s); ok {
		t.Error("a stamp is trusted just after a Create")
	}
	mtimes(t, s.Root, time.Now().Add(-3*time.Second))
	if _, ok := stamp(t, s); !ok {
		t.Error("a stamp 3 s old is not trusted")
	}
}

func TestStampFutureMtimeIsNotTrusted(t *testing.T) {
	s := quiet(t)
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(s.Root, "tmp"), future, future); err != nil {
		t.Fatal(err)
	}
	if _, ok := stamp(t, s); ok {
		t.Error("an mtime in the future is trusted")
	}
}

func TestStampEmptyStore(t *testing.T) {
	s := &filestore.Store{Root: filepath.Join(t.TempDir(), "none")}
	before, ok := stamp(t, s)
	create(t, s, "cards/a/events/one.md")
	if after, trusted, err := s.Stamp(context.Background()); err != nil || trusted && ok && after == before {
		t.Errorf("after the first Create: %q then %q, %v", before, after, err)
	}
}

func TestStampMovesOnRemovedPage(t *testing.T) {
	s := quiet(t)
	create(t, s, "cards/a/events/two.md")
	mtimes(t, s.Root, time.Now().Add(-time.Hour))
	cached := store.Cached(s, t.TempDir())
	ctx := context.Background()
	if _, err := cached.Latest(ctx, "cards/a/events/two.md"); err != nil {
		t.Fatal(err)
	}
	before, ok := stamp(t, s)
	dir, err := s.PageDir("cards/a/events/two.md")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	after, trusted, err := s.Stamp(ctx)
	if err != nil || !ok || trusted && after == before {
		t.Errorf("after removing a page: %q then %q trusted %v, %v", before, after, trusted, err)
	}
	rows, err := cached.List(ctx)
	if err != nil || len(rows) != 2 || !rows[1].Gone {
		t.Errorf("Cached.List = %+v, %v; want the removed page, gone", rows, err)
	}
}

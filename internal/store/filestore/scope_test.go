package filestore_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

func scoped(t *testing.T) *filestore.Store {
	t.Helper()
	s := &filestore.Store{Root: t.TempDir(), Workspace: "w", Project: "p"}
	for _, p := range []string{
		"cards/b1/events/e2.md", "cards/b1/events/e1.md", "cards/a1/events/e3.md",
		"cards/a1/claims/s1.md", "board/events/x1.md", "other/notes.md",
	} {
		create(t, s, p)
	}
	return s
}

func TestListUnderMatchesListFiltered(t *testing.T) {
	s := scoped(t)
	all, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"cards/", "cards/a1/", "cards/b1/", "board/", "other/", "cards/zz/"} {
		var want []store.Summary
		for _, r := range all {
			if strings.HasPrefix(r.Path, prefix) {
				want = append(want, r)
			}
		}
		got, err := s.ListUnder(context.Background(), prefix)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("ListUnder(%q) = %v, want %v", prefix, got, want)
		}
	}
}

func TestListUnderMissingPrefix(t *testing.T) {
	s := &filestore.Store{Root: t.TempDir(), Workspace: "w", Project: "p"}
	rows, err := s.ListUnder(context.Background(), "cards/nope/")
	if err != nil || len(rows) != 0 {
		t.Fatalf("rows = %v, err = %v", rows, err)
	}
	names, err := s.Names(context.Background(), "cards/")
	if err != nil || len(names) != 0 {
		t.Fatalf("names = %v, err = %v", names, err)
	}
}

func TestNamesListsDirectoriesSorted(t *testing.T) {
	s := scoped(t)
	// a plain file and an empty directory: the file is no name; the directory is kept,
	// and ListUnder shows it holds nothing.
	if err := os.WriteFile(filepath.Join(s.Root, "w", "p", "pages", "cards", "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.Root, "w", "p", "pages", "cards", "c0"), 0o755); err != nil {
		t.Fatal(err)
	}
	names, err := s.Names(context.Background(), "cards/")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a1", "b1", "c0"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	if rows, err := s.ListUnder(context.Background(), "cards/c0/"); err != nil || len(rows) != 0 {
		t.Fatalf("empty dir rows = %v, err = %v", rows, err)
	}
}

func TestListUnderKeepsStamp(t *testing.T) {
	s := scoped(t)
	mtimes(t, s.Root, time.Now().Add(-time.Hour))
	before, ok := stamp(t, s)
	if !ok {
		t.Fatal("quiet store: stamp not vouched")
	}
	if _, err := s.ListUnder(context.Background(), "cards/a1/"); err != nil {
		t.Fatal(err)
	}
	after, ok, err := s.Stamp(context.Background())
	if err != nil || !ok || after != before {
		t.Fatalf("stamp after ListUnder = %q %v %v, want %q", after, ok, err, before)
	}
}

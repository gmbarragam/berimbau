package filestore

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"berimbau/internal/store"
)

func TestCreateSyncsEveryDirectoryUpToTheRoot(t *testing.T) {
	top := t.TempDir()
	s := &Store{Root: filepath.Join(top, "store")}
	var synced []string
	real := syncDir
	t.Cleanup(func() { syncDir = real })
	syncDir = func(dir string) error {
		synced = append(synced, dir)
		return real(dir)
	}
	if err := s.Create(context.Background(), store.NewPage{Path: "cards/c/events/e.md", Body: "x"}); err != nil {
		t.Fatal(err)
	}
	page := filepath.Join(s.base(), "pages", "cards", "c", "events", "e.md")
	want := []string{page}
	for dir := page; dir != top; {
		dir = filepath.Dir(dir)
		want = append(want, dir)
	}
	if !slices.Equal(synced, want) {
		t.Errorf("synced\n%q\nwant\n%q", synced, want)
	}

	broken := errors.New("disk")
	syncDir = func(string) error { return broken }
	if err := s.Create(context.Background(), store.NewPage{Path: "cards/c/events/f.md", Body: "x"}); !errors.Is(err, broken) {
		t.Errorf("Create said %v for a version whose name may not be on the disk", err)
	}
}

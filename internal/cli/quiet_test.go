package cli_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/store"
)

type reads struct {
	store.Pages
	n *atomic.Int64
}

func (r reads) List(ctx context.Context) ([]store.Summary, error) {
	r.n.Add(1)
	return r.Pages.List(ctx)
}

func (r reads) Latest(ctx context.Context, path string) (store.Version, error) {
	r.n.Add(1)
	return r.Pages.Latest(ctx, path)
}

func (r reads) First(ctx context.Context, path string) (store.Version, error) {
	r.n.Add(1)
	return r.Pages.First(ctx, path)
}

type listCount struct {
	store.Pages
	n *atomic.Int64
}

func (l listCount) List(ctx context.Context) ([]store.Summary, error) {
	l.n.Add(1)
	return l.Pages.List(ctx)
}

// TestCardCommandMakesNoFullList: berimbau card on a file store reads the card's pages,
// not the whole store, through the wrappers the command puts around it.
func TestCardCommandMakesNoFullList(t *testing.T) {
	var n atomic.Int64
	t.Cleanup(cli.CountReads(func(p store.Pages) store.Pages { return listCount{p, &n} }))

	r := activeBoard(t)
	var id string
	for _, title := range []string{"one", "two", "three"} {
		id = newID(t, r, title)
	}
	t.Chdir(r.root)
	out := r.ok("card", id)
	if !strings.Contains(out, id) {
		t.Fatalf("card output lacks the id %s:\n%s", id, out)
	}
	n.Store(0)
	r.ok("card", strings.ToUpper(id))
	if got := n.Load(); got != 0 {
		t.Errorf("card made %d full Lists of the store, want none", got)
	}
}

// quieten sets every directory of root's store back past the stamp's wait.
func quieten(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(root, ".berimbau", "store"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		old := time.Now().Add(-3 * time.Second)
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestNeighbourCountUsesKeptStore: a quiet tick reads no pages of its own board or of
// the neighbour it counts, and a claim on the neighbour is counted by the next read.
func TestNeighbourCountUsesKeptStore(t *testing.T) {
	var n atomic.Int64
	t.Cleanup(cli.CountReads(func(p store.Pages) store.Pages { return reads{p, &n} }))

	other := newRepo(t)
	other.ok("init", "--runner", "none")
	release := filepath.Join(t.TempDir(), "go")
	_, id := agentBoard(t, other, "while [ ! -f '"+release+"' ]; do sleep 0.1; done")
	mine := activeBoard(t)
	mine.ok("add", "--no-take", "mine")
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	register(t, boards.Board{Path: mine.root}, boards.Board{Path: other.root})

	used := func() int {
		t.Helper()
		t.Chdir(mine.root)
		var v struct{ Machine *struct{ Used int } }
		if err := json.Unmarshal([]byte(mine.ok("status", "--all", "--json")), &v); err != nil || v.Machine == nil {
			t.Fatalf("status --all: %+v %v", v, err)
		}
		return v.Machine.Used
	}
	quiet := func() {
		t.Helper()
		quieten(t, mine.root)
		quieten(t, other.root)
		t.Chdir(mine.root)
		mine.ok("tick")
		mine.ok("tick")
		before := n.Load()
		mine.ok("tick")
		if got := n.Load() - before; got != 0 {
			t.Errorf("a quiet tick made %d reads of the stores, want none", got)
		}
	}
	quiet()
	if got := used(); got != 0 {
		t.Fatalf("used = %d before any claim", got)
	}
	passUntil(t, other, id, "running")
	if got := used(); got != 1 {
		t.Errorf("used = %d after the neighbour claimed a card, want 1", got)
	}
	quiet()
}

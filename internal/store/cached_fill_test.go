package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/store"
)

// fillWorkers is the cache's own, restated: the test fails if the two part.
const fillWorkers = 64

// hooked is inner with a hook before each Latest; a hook's error is Latest's answer.
type hooked struct {
	store.Pages
	calls  atomic.Int32
	before func(ctx context.Context, path string) error
}

func (h *hooked) Latest(ctx context.Context, path string) (store.Version, error) {
	h.calls.Add(1)
	if h.before != nil {
		if err := h.before(ctx, path); err != nil {
			return store.Version{}, err
		}
	}
	return h.Pages.Latest(ctx, path)
}

func pagePaths(t *testing.T, s store.Pages, dir string, n int) []string {
	t.Helper()
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf("%s/p%03d.md", dir, i)
		if err := s.Create(ctx, store.NewPage{Path: paths[i], Body: fmt.Sprintf("# P\n\n%d\n", i)}); err != nil {
			t.Fatal(err)
		}
	}
	return paths
}

// cacheFiles is the bytes of every page file of dir, by page path.
func cacheFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	root := filepath.Join(dir, "pages")
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		files[strings.TrimSuffix(filepath.ToSlash(rel), ".json")] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func list(t *testing.T, s store.Pages) []store.Summary {
	t.Helper()
	rows, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestCachedFillsInParallel(t *testing.T) {
	alice, _ := stores(t)
	const n = 3*fillWorkers + 5 // the last group is a partial one
	paths := pagePaths(t, alice, "cards/a", n)

	var mu sync.Mutex
	var arrived, inFlight, peak int
	full := make(chan struct{}) // closed when the group in flight is complete
	stuck, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	inner := &hooked{Pages: alice, before: func(context.Context, string) error {
		mu.Lock()
		arrived++
		inFlight++
		peak = max(peak, inFlight)
		wait := full
		if arrived%fillWorkers == 0 || arrived > n-n%fillWorkers {
			close(full)
			full = make(chan struct{})
		}
		mu.Unlock()
		select {
		case <-wait:
		case <-stuck.Done():
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
		return nil
	}}
	dir := t.TempDir()
	c := store.Cached(inner, dir)
	list(t, c)
	if got := inner.calls.Load(); got != n {
		t.Errorf("after List: %d inner Latest calls, want %d", got, n)
	}
	if peak != fillWorkers {
		t.Errorf("peak in flight = %d, want %d", peak, fillWorkers)
	}
	if got := len(cacheFiles(t, dir)); got != n {
		t.Errorf("%d cache files, want %d", got, n)
	}
	for _, p := range paths {
		if _, err := c.Latest(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if got := inner.calls.Load(); got != n {
		t.Errorf("after Latest: %d inner Latest calls, want still %d", got, n)
	}
}

func TestCachedStoppedFillIsFinished(t *testing.T) {
	const n, k = 4 * fillWorkers, fillWorkers + 7
	for name, stop := range map[string]func(cancel context.CancelFunc) error{
		"an error":          func(context.CancelFunc) error { return errors.New("the store is down") },
		"the context ended": func(cancel context.CancelFunc) error { cancel(); return context.Canceled },
	} {
		t.Run(name, func(t *testing.T) {
			alice, _ := stores(t)
			pagePaths(t, alice, "cards/a", n)
			whole := t.TempDir()
			list(t, store.Cached(alice, whole))
			want := cacheFiles(t, whole)

			fill, cancel := context.WithCancel(ctx)
			defer cancel()
			var calls atomic.Int32
			inner := &hooked{Pages: alice, before: func(context.Context, string) error {
				if calls.Add(1) > k {
					return stop(cancel)
				}
				return nil
			}}
			dir := t.TempDir()
			if _, err := store.Cached(inner, dir).List(fill); err != nil {
				t.Fatal(err)
			}
			got := cacheFiles(t, dir)
			if len(got) == 0 || len(got) >= n {
				t.Fatalf("%d files after a stopped fill, want some of %d", len(got), n)
			}
			for p, data := range got {
				if data != want[p] {
					t.Errorf("%s = %q, want %q", p, data, want[p])
				}
			}

			again := &hooked{Pages: alice}
			list(t, store.Cached(again, dir))
			if c := int(again.calls.Load()); c != n-len(got) {
				t.Errorf("the next fill made %d calls, want %d", c, n-len(got))
			}
			after := cacheFiles(t, dir)
			if len(after) != len(want) {
				t.Errorf("%d files, want %d", len(after), len(want))
			}
			for p, data := range want {
				if after[p] != data {
					t.Errorf("%s = %q, want %q", p, after[p], data)
				}
			}
		})
	}
}

// renamed serves the same pages as another version each.
type renamed struct {
	store.Pages
	by string
}

func (r renamed) Latest(ctx context.Context, path string) (store.Version, error) {
	v, err := r.Pages.Latest(ctx, path)
	v.ID, v.Body = r.by+v.ID, v.Body+r.by+"\n"
	return v, err
}

func TestCachedFillsAgreeOnTheFirstVersion(t *testing.T) {
	alice, _ := stores(t)
	paths := pagePaths(t, alice, "board", 3*fillWorkers)
	dir := t.TempDir()
	a, b := store.Cached(renamed{alice, "a"}, dir), store.Cached(renamed{alice, "b"}, dir)
	var wg sync.WaitGroup
	for _, c := range []store.Pages{a, b} {
		wg.Go(func() {
			if _, err := c.List(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	files := cacheFiles(t, dir)
	for _, p := range paths {
		va, errA := a.Latest(ctx, p)
		vb, errB := b.Latest(ctx, p)
		var file store.Version
		if err := errors.Join(errA, errB, json.Unmarshal([]byte(files[p]), &file)); err != nil {
			t.Fatal(err)
		}
		if va.ID != file.ID || vb.ID != file.ID || va.Body != file.Body || vb.Body != file.Body {
			t.Errorf("%s: a = %s, b = %s, the file holds %s", p, va.ID, vb.ID, file.ID)
		}
	}
	left, err := os.ReadDir(filepath.Join(dir, "tmp"))
	if err != nil || len(left) != 0 {
		t.Errorf("tmp holds %d files (%v), want none", len(left), err)
	}
}

func TestCachedFillSkipsWhatItNeedNot(t *testing.T) {
	const gone = "cards/a/p001.md"
	for name, tc := range map[string]struct {
		dir          string
		pages        int
		cached       bool // every page has its file before the List that counts
		delete       bool // gone is deleted after it was cached
		notFound     bool // gone is listed, and Latest does not find it
		calls, files int
	}{
		"empty store":        {},
		"every page cached":  {dir: "cards/a", pages: 3, cached: true, files: 3},
		"outside the board":  {dir: "notes", pages: 3},
		"deleted but cached": {dir: "cards/a", pages: 3, cached: true, delete: true, files: 3},
		"deleted since List": {dir: "cards/a", pages: 2 * fillWorkers, notFound: true, calls: 2 * fillWorkers, files: 2*fillWorkers - 1},
	} {
		t.Run(name, func(t *testing.T) {
			alice, _ := stores(t)
			pagePaths(t, alice, tc.dir, tc.pages)
			dir := t.TempDir()
			if tc.cached {
				list(t, store.Cached(alice, dir))
			}
			if tc.delete {
				if err := alice.Delete(gone); err != nil {
					t.Fatal(err)
				}
			}
			inner := &hooked{Pages: alice}
			if tc.notFound {
				inner.before = func(_ context.Context, path string) error {
					if path == gone {
						return store.ErrNotFound
					}
					return nil
				}
			}
			rows := list(t, store.Cached(inner, dir))
			if got := int(inner.calls.Load()); got != tc.calls {
				t.Errorf("%d inner Latest calls, want %d", got, tc.calls)
			}
			if got := len(cacheFiles(t, dir)); got != tc.files {
				t.Errorf("%d cache files, want %d", got, tc.files)
			}
			if tc.delete && (len(rows) != tc.pages || rows[1].Path != gone || !rows[1].Gone) {
				t.Errorf("rows = %+v, want %s listed as gone", rows, gone)
			}
		})
	}
}

func TestCachedFillReadsOldFiles(t *testing.T) {
	alice, _ := stores(t)
	paths := pagePaths(t, alice, "cards/a", 3)
	dir := t.TempDir()
	const old = `{"id":"OLD","path":"cards/a/p000.md","body":"# Old\n","updated_at":"2026-01-02T03:04:05Z"}`
	file := filepath.Join(dir, "pages", "cards", "a", "p000.md.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	var want store.Version
	if err := json.Unmarshal([]byte(old), &want); err != nil {
		t.Fatal(err)
	}
	stored, err := alice.Latest(ctx, paths[0])
	if err != nil {
		t.Fatal(err)
	}
	want.Supersedes = stored.ID
	c := store.Cached(alice, dir)
	list(t, c)
	if got := cacheFiles(t, dir); got[paths[0]] != old || len(got) != 3 {
		t.Errorf("files = %q, want 3 with the old one untouched", got)
	}
	got, err := c.Latest(ctx, paths[0])
	if err != nil || got != want || want.Body != "# Old\n" {
		t.Errorf("Latest = %+v, %v, want %+v", got, err, want)
	}
}

func TestCachedListUnderFillsOnlyItsPrefix(t *testing.T) {
	alice, _ := stores(t)
	pagePaths(t, alice, "cards/a", 2)
	pagePaths(t, alice, "cards/b", 2)
	dir := t.TempDir()
	if _, err := store.Cached(alice, dir).(store.Scoper).ListUnder(ctx, "cards/a/"); err != nil {
		t.Fatal(err)
	}
	got := cacheFiles(t, dir)
	if len(got) != 2 || got["cards/a/p000.md"] == "" || got["cards/a/p001.md"] == "" {
		t.Errorf("files = %q, want card a's two", got)
	}
}

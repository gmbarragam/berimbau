package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"berimbau/internal/store/internal/linkfile"
)

// deleted is the Supersedes of a cached page that is gone from the store.
const deleted = "deleted"

// fillWorkers is how many pages of a listing are fetched and written at once. Each
// write waits for its own sync, and syncs that wait together share journal commits.
const fillWorkers = 64

// Cached keeps, in dir, the first version of each page it sees, forever. It refetches
// a page only when List shows its UpdatedAt moved. When the store holds a different
// version from the cached one (an overwrite, or a delete and recreate), Latest returns
// the cached version with Supersedes set to the store's version ID, and First returns
// the cached version. A page gone from the store stays in List and is served from the
// cache with Supersedes set. Processes may share dir.
//
// List and ListUnder fill the missing pages under cards/ and board/ before they return,
// from fillWorkers goroutines, so inner's Latest must be safe for concurrent use. A fill
// that stops early (an error, a done context, a killed process) is safe: each file is
// written and synced in tmp/ and only then linked, so it is whole or absent. The link
// never replaces a file, so of two processes the first writer wins and every process
// reads that file. A link lost in a power cut leaves the page absent, to be fetched
// again.
//
// It is the only witness of one forgery on ai-memory: a person's key can delete a
// page (memory_delete_page removes every version; grants are read or write, and write
// includes delete), and create_only then succeeds on that path with one version. A
// machine that never saw the original cannot tell.
func Cached(inner Pages, dir string) Pages {
	c := &cached{inner: inner, dir: dir, listed: map[string]listing{}, fetched: map[string]Version{}, firsts: map[string]Version{}}
	// inner's stamp covers the rows List adds too: a page gone from the store was in it
	// once, and leaving it changed the stamp.
	st, _ := inner.(Stamper)
	sc, hasScope := inner.(Scoper)
	ck, _ := inner.(ClosedChecker)
	c.scoper = sc
	// Only a Scoper inner makes a Scoper cached: without one, ai-memory stays on one List.
	// c has the methods itself; the wrapper shows only Pages and what is named here.
	var own Scoper
	if hasScope {
		own = c
	}
	return With(struct{ Pages }{c}, st, own, ck)
}

type cached struct {
	inner  Pages
	scoper Scoper // inner's, set only when inner has one
	dir    string

	mu      sync.Mutex
	listed  map[string]listing // from the last List
	fetched map[string]Version // the store's latest version, as last fetched
	firsts  map[string]Version // the files of dir this value has read: they are written once
}

type listing struct {
	updatedAt time.Time
	gone      bool
}

func (c *cached) Create(ctx context.Context, p NewPage) error { return c.inner.Create(ctx, p) }

func (c *cached) Changed(ctx context.Context, since time.Time, cursor string) ([]Summary, string, error) {
	return c.inner.Changed(ctx, since, cursor)
}

func (c *cached) List(ctx context.Context) ([]Summary, error) {
	rows, err := c.inner.List(ctx)
	if err != nil {
		return nil, err
	}
	listed, rows, missing, err := c.addGone(rows, "")
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.listed = listed
	c.mu.Unlock()
	c.fill(ctx, missing)
	return rows, nil
}

// ListUnder is List for the pages under prefix: inner's rows there, and the pages gone
// from the store found by walking only the cache directory of prefix. It adds to what
// List listed, since it is a partial view.
func (c *cached) ListUnder(ctx context.Context, prefix string) ([]Summary, error) {
	rows, err := c.scoper.ListUnder(ctx, prefix)
	if err != nil {
		return nil, err
	}
	listed, rows, missing, err := c.addGone(rows, prefix)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	for p, l := range listed {
		c.listed[p] = l
	}
	c.mu.Unlock()
	c.fill(ctx, missing)
	return rows, nil
}

// fill caches the pages at paths, which have no file, from fillWorkers goroutines, and
// returns when all of them have ended. It is best effort: a page deleted since the List
// is skipped, and any other failure, or a done ctx, stops it. A later Latest of a page it
// did not cache meets the same condition and reports it.
func (c *cached) fill(ctx context.Context, paths []string) {
	var (
		next atomic.Int64
		stop atomic.Bool
		wg   sync.WaitGroup
	)
	for range min(fillWorkers, len(paths)) {
		wg.Go(func() {
			for !stop.Load() && ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(paths) {
					return
				}
				if _, _, err := c.fetch(ctx, paths[i]); err != nil && !errors.Is(err, ErrNotFound) {
					stop.Store(true)
				}
			}
		})
	}
	wg.Wait()
}

// Names is the names under prefix, in the store and in the cache. A page counts as a
// name under its parent, as in the file store where it is a directory: a cached page,
// the file <name>.md.json, is named <name>.md, so a page gone from the store is named too.
func (c *cached) Names(ctx context.Context, prefix string) ([]string, error) {
	names, err := c.scoper.Names(ctx, prefix)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(c.dir, "pages", filepath.FromSlash(prefix)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		} else if page, ok := strings.CutSuffix(e.Name(), ".json"); ok && strings.HasSuffix(page, ".md") {
			names = append(names, page)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// addGone adds to rows the cached pages under prefix that the store no longer lists,
// and returns the listings of all rows, the rows sorted, and the paths under cards/ and
// board/ that the store lists and dir has no file for.
func (c *cached) addGone(rows []Summary, prefix string) (map[string]listing, []Summary, []string, error) {
	listed := make(map[string]listing, len(rows))
	filed := make(map[string]bool, len(rows))
	for _, r := range rows {
		listed[r.Path] = listing{updatedAt: r.UpdatedAt}
	}
	root := filepath.Join(c.dir, "pages")
	err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(prefix)), func(file string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".json") {
			return err
		}
		rel, _ := filepath.Rel(root, strings.TrimSuffix(file, ".json"))
		path := filepath.ToSlash(rel)
		if _, ok := listed[path]; ok {
			filed[path] = true
			return nil
		}
		v, err := c.read(path)
		if err != nil {
			return err
		}
		listed[path] = listing{updatedAt: v.UpdatedAt, gone: true}
		rows = append(rows, Summary{Path: path, Title: v.Title, Kind: v.Kind, Tier: v.Tier, UpdatedAt: v.UpdatedAt, Gone: true})
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	slices.SortFunc(rows, func(a, b Summary) int { return strings.Compare(a.Path, b.Path) })
	var missing []string
	for _, r := range rows {
		if !r.Gone && !filed[r.Path] && (strings.HasPrefix(r.Path, "cards/") || strings.HasPrefix(r.Path, "board/")) {
			missing = append(missing, r.Path)
		}
	}
	return listed, rows, missing, nil
}

func (c *cached) Latest(ctx context.Context, path string) (Version, error) {
	first, err := c.read(path)
	if errors.Is(err, fs.ErrNotExist) {
		first, v, err := c.fetch(ctx, path)
		if err != nil {
			return Version{}, err
		}
		return mark(first, v), nil
	}
	if err != nil {
		return Version{}, err
	}

	c.mu.Lock()
	l, known := c.listed[path]
	v, fetched := c.fetched[path]
	c.mu.Unlock()
	switch {
	case l.gone:
		first.Supersedes = deleted
		return first, nil
	case known && fetched && l.updatedAt.Equal(v.UpdatedAt):
		return mark(first, v), nil
	case known && !fetched && l.updatedAt.Equal(first.UpdatedAt):
		return first, nil
	}
	v, err = c.inner.Latest(ctx, path)
	if errors.Is(err, ErrNotFound) {
		first.Supersedes = deleted
		return first, nil
	}
	if err != nil {
		return Version{}, err
	}
	c.remember(path, v)
	return mark(first, v), nil
}

// fetch reads a page that has no file from the store and caches it. It returns the
// version that counts and the store's latest.
func (c *cached) fetch(ctx context.Context, path string) (first, latest Version, err error) {
	if latest, err = c.inner.Latest(ctx, path); err != nil {
		return Version{}, Version{}, err
	}
	if first, err = c.keep(path, latest); err != nil {
		return Version{}, Version{}, err
	}
	c.remember(path, latest)
	return first, latest, nil
}

func (c *cached) First(ctx context.Context, path string) (Version, error) {
	first, err := c.read(path)
	if err == nil && first.Supersedes == "" {
		return first, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Version{}, err
	}
	v, err := c.inner.First(ctx, path)
	if errors.Is(err, ErrNotFound) && first.Supersedes != "" {
		// The cache saw the page only after an overwrite, and the store has since
		// deleted it: the first version was never seen and cannot be recovered.
		return Version{}, fmt.Errorf("%w: %s: deleted from the store after an overwrite", ErrUnrecoverable, path)
	}
	return v, err
}

// mark returns the cached first version, flagged when the store now holds another.
func mark(first, latest Version) Version {
	if latest.ID != first.ID {
		first.Supersedes = latest.ID
	}
	return first
}

func (c *cached) remember(path string, v Version) {
	c.mu.Lock()
	c.fetched[path] = v
	c.mu.Unlock()
}

func (c *cached) file(path string) (string, error) {
	if path == "." || !fs.ValidPath(path) {
		return "", fmt.Errorf("store: invalid page path %q", path)
	}
	return filepath.Join(c.dir, "pages", filepath.FromSlash(path)+".json"), nil
}

func (c *cached) read(path string) (Version, error) {
	c.mu.Lock()
	v, ok := c.firsts[path]
	c.mu.Unlock()
	if ok {
		return v, nil
	}
	file, err := c.file(path)
	if err != nil {
		return v, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, err
	}
	c.mu.Lock()
	c.firsts[path] = v
	c.mu.Unlock()
	return v, nil
}

// keep caches v as path's first version unless another process cached one first,
// and returns the version that counts.
func (c *cached) keep(path string, v Version) (Version, error) {
	file, err := c.file(path)
	if err != nil {
		return Version{}, err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return Version{}, err
	}
	err = linkfile.Create(filepath.Join(c.dir, "tmp"), file, data)
	if errors.Is(err, fs.ErrExist) {
		return c.read(path)
	}
	return v, err
}

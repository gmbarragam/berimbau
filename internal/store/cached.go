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
	"time"

	"berimbau/internal/store/internal/linkfile"
)

// deleted is the Supersedes of a cached page that is gone from the store.
const deleted = "deleted"

// Cached keeps, in dir, the first version of each page it sees, forever. It refetches
// a page only when List shows its UpdatedAt moved. When the store holds a different
// version from the cached one (an overwrite, or a delete and recreate), Latest returns
// the cached version with Supersedes set to the store's version ID, and First returns
// the cached version. A page gone from the store stays in List and is served from the
// cache with Supersedes set. Processes may share dir.
//
// It is the only witness of one forgery on ai-memory: a person's key can delete a
// page (memory_delete_page removes every version; grants are read or write, and write
// includes delete), and create_only then succeeds on that path with one version. A
// machine that never saw the original cannot tell.
func Cached(inner Pages, dir string) Pages {
	c := &cached{inner: inner, dir: dir, listed: map[string]listing{}, fetched: map[string]Version{}, firsts: map[string]Version{}}
	// inner's stamp covers the rows List adds too: a page gone from the store was in it
	// once, and leaving it changed the stamp.
	return Forward(c, inner)
}

type cached struct {
	inner Pages
	dir   string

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
	listed := make(map[string]listing, len(rows))
	for _, r := range rows {
		listed[r.Path] = listing{updatedAt: r.UpdatedAt}
	}
	root := filepath.Join(c.dir, "pages")
	err = filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".json") {
			return err
		}
		rel, _ := filepath.Rel(root, strings.TrimSuffix(file, ".json"))
		path := filepath.ToSlash(rel)
		if _, ok := listed[path]; ok {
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
		return nil, err
	}
	slices.SortFunc(rows, func(a, b Summary) int { return strings.Compare(a.Path, b.Path) })
	c.mu.Lock()
	c.listed = listed
	c.mu.Unlock()
	return rows, nil
}

func (c *cached) Latest(ctx context.Context, path string) (Version, error) {
	first, err := c.read(path)
	if errors.Is(err, fs.ErrNotExist) {
		v, err := c.inner.Latest(ctx, path)
		if err != nil {
			return v, err
		}
		if first, err = c.keep(path, v); err != nil {
			return Version{}, err
		}
		c.remember(path, v)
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

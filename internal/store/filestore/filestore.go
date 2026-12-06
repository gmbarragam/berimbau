// Package filestore is store.Pages on a local directory, behaving like ai-memory:
// create-only pages, versions kept on overwrite, bodies rewritten on write when
// Scrub is set.
package filestore

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"berimbau/internal/store"
	"berimbau/internal/store/internal/linkfile"
)

// Store keeps each version as the JSON GET /pages/{path} would return, in
// <Root>/<Workspace>/<Project>/pages/<path>/v000001.json, v000002.json, ...
// Two Store values on one root with different Authors act as two people.
type Store struct {
	Root, Workspace, Project string
	Author                   string              // stamped on every version; "" behaves like root
	Now                      func() time.Time    // nil means time.Now
	Scrub                    func(string) string // nil in prod; tests plug page.Scrub to behave like the server
	PageSize                 int                 // rows per Changed batch; 0 means 100
}

var _ store.Pages = (*Store)(nil)

var versionName = regexp.MustCompile(`^v\d{6}\.json$`)

func (s *Store) base() string { return filepath.Join(s.Root, s.Workspace, s.Project) }

func (s *Store) pageDir(path string) (string, error) {
	if path == "." || !fs.ValidPath(path) {
		return "", fmt.Errorf("filestore: invalid page path %q", path)
	}
	return filepath.Join(s.base(), "pages", filepath.FromSlash(path)), nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) scrub(v string) string {
	if s.Scrub != nil {
		return s.Scrub(v)
	}
	return v
}

func (s *Store) Create(_ context.Context, p store.NewPage) error {
	dir, err := s.pageDir(p.Path)
	if err != nil {
		return err
	}
	now := s.now()
	body := s.scrub(p.Body)
	v := store.Version{
		ID: rand.Text(), Path: p.Path, Title: title(body), Kind: p.Kind, Tier: p.Tier, Body: body,
		Pinned: p.Pinned, Author: s.Author, CreatedAt: now, UpdatedAt: now,
	}
	err = s.link(dir, 1, v)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s", store.ErrExists, p.Path)
	}
	return err
}

func (s *Store) Latest(_ context.Context, path string) (store.Version, error) {
	dir, err := s.pageDir(path)
	if err != nil {
		return store.Version{}, err
	}
	n, err := lastVersion(dir)
	if err != nil {
		return store.Version{}, err
	}
	if n == 0 {
		return store.Version{}, fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	return read(dir, n)
}

func (s *Store) First(_ context.Context, path string) (store.Version, error) {
	dir, err := s.pageDir(path)
	if err != nil {
		return store.Version{}, err
	}
	v, err := read(dir, 1)
	if errors.Is(err, fs.ErrNotExist) {
		return v, fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	return v, err
}

func (s *Store) List(_ context.Context) ([]store.Summary, error) {
	root := filepath.Join(s.base(), "pages")
	var rows []store.Summary
	err := filepath.WalkDir(root, func(dir string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !d.IsDir() {
			return err
		}
		n, err := lastVersion(dir)
		if err != nil || n == 0 {
			return err
		}
		v, err := read(dir, n)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		rows = append(rows, store.Summary{Path: v.Path, Title: v.Title, Kind: v.Kind, Tier: v.Tier, UpdatedAt: v.UpdatedAt})
		return nil
	})
	slices.SortFunc(rows, func(a, b store.Summary) int { return strings.Compare(a.Path, b.Path) })
	return rows, err
}

// Changed returns rows with UpdatedAt >= since in (UpdatedAt, Path) order. The cursor
// is "<rfc3339nano>|<path>" of the last row returned.
func (s *Store) Changed(ctx context.Context, since time.Time, cursor string) ([]store.Summary, string, error) {
	rows, err := s.List(ctx)
	if err != nil {
		return nil, "", err
	}
	after := store.Summary{UpdatedAt: since}
	if cursor != "" {
		ts, path, ok := strings.Cut(cursor, "|")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if !ok || err != nil {
			return nil, "", fmt.Errorf("filestore: bad cursor %q", cursor)
		}
		after = store.Summary{UpdatedAt: t, Path: path}
	}
	order := func(a, b store.Summary) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), strings.Compare(a.Path, b.Path))
	}
	rows = slices.DeleteFunc(rows, func(r store.Summary) bool {
		return r.UpdatedAt.Before(since) || cursor != "" && order(r, after) <= 0
	})
	slices.SortFunc(rows, order)
	size := cmp.Or(s.PageSize, 100)
	if len(rows) <= size {
		return rows, "", nil
	}
	last := rows[size-1]
	return rows[:size], last.UpdatedAt.Format(time.RFC3339Nano) + "|" + last.Path, nil
}

// Overwrite is a test helper: it appends a version, as memory_write_page without
// create_only does.
func (s *Store) Overwrite(path, body string) error {
	dir, err := s.pageDir(path)
	if err != nil {
		return err
	}
	for {
		n, err := lastVersion(dir)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("%w: %s", store.ErrNotFound, path)
		}
		prev, err := read(dir, n)
		if err != nil {
			return err
		}
		v := prev
		v.ID, v.Body, v.Author, v.UpdatedAt, v.Supersedes = rand.Text(), s.scrub(body), s.Author, s.now(), prev.ID
		v.Title = title(v.Body)
		if err := s.link(dir, n+1, v); !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
}

// Delete is a test helper: it removes every version, as memory_delete_page does.
func (s *Store) Delete(path string) error {
	dir, err := s.pageDir(path)
	if err != nil {
		return err
	}
	n, err := lastVersion(dir)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	for i := 1; i <= n; i++ {
		if err := os.Remove(versionPath(dir, i)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	os.Remove(dir) // fails, harmlessly, when the directory also holds deeper pages
	return nil
}

func (s *Store) link(dir string, n int, v store.Version) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return linkfile.Create(filepath.Join(s.base(), "tmp"), versionPath(dir, n), data)
}

func versionPath(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("v%06d.json", n)) }

// lastVersion returns the highest version number in dir, 0 when there is none.
func lastVersion(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	n := 0
	for _, e := range entries {
		if versionName.MatchString(e.Name()) {
			fmt.Sscanf(e.Name(), "v%06d.json", &n)
		}
	}
	return n, err
}

func read(dir string, n int) (store.Version, error) {
	var v store.Version
	data, err := os.ReadFile(versionPath(dir, n))
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(data, &v)
}

// title is what ai-memory takes as a page's title: its first "# " heading.
func title(body string) string {
	for line := range strings.Lines(body) {
		if h, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(h)
		}
	}
	return ""
}

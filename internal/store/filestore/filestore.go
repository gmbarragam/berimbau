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
	"strconv"
	"strings"
	"sync"
	"syscall"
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

	mu   sync.Mutex
	rows map[string]listed // by version file: what List read there, while the file is the same
	dirs []string          // the directories the last List found a directory in: what Stamp reads
}

// stampSlack is how long a directory must have been left alone before Stamp vouches for
// its mtime. A file system stamps with a coarse clock, so a write that follows another
// within one step of that clock leaves the mtime as it was; no such write can follow
// once the clock has moved on.
const stampSlack = 2 * time.Second

// Stamp is the mtimes of tmp, which every Create puts a file in and takes it out of,
// and of the page directories that held a directory, or no version, at the last List:
// a page that appears or goes changes its parent's. It does not see a version file
// added by hand, removed or rewritten in a page directory that stays. It assumes a
// local file system. An mtime younger than stampSlack, or ahead of now, is not trusted.
func (s *Store) Stamp(_ context.Context) (string, bool, error) {
	s.mu.Lock()
	dirs := s.dirs
	s.mu.Unlock()
	if dirs == nil {
		return "", false, nil // no List yet
	}
	now, ok := time.Now(), true
	var b strings.Builder
	for _, dir := range append([]string{filepath.Join(s.base(), "tmp")}, dirs...) {
		fi, err := os.Stat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, nil // tmp before the first write included
		}
		if err != nil {
			return "", false, err
		}
		m := fi.ModTime()
		ok = ok && now.Sub(m) > stampSlack
		b.WriteString(strconv.FormatInt(m.UnixNano(), 36))
		b.WriteByte(' ')
	}
	return b.String(), ok, nil
}

// listed is the row List made from a version file, and the file it read.
type listed struct {
	file os.FileInfo
	row  store.Summary
}

var (
	_ store.Pages   = (*Store)(nil)
	_ store.Stamper = (*Store)(nil)
	_ store.Scoper  = (*Store)(nil)
)

var versionName = regexp.MustCompile(`^v\d{6}\.json$`)

func (s *Store) base() string { return filepath.Join(s.Root, s.Workspace, s.Project) }

// PageDir is the directory of the page's versions.
func (s *Store) PageDir(path string) (string, error) {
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
	dir, err := s.PageDir(p.Path)
	if err != nil {
		return err
	}
	now := s.now()
	body := s.scrub(p.Body)
	v := store.Version{
		ID: rand.Text(), Path: p.Path, Title: Title(body), Kind: p.Kind, Tier: p.Tier, Body: body,
		Pinned: p.Pinned, Author: s.Author, CreatedAt: now, UpdatedAt: now,
	}
	err = s.Link(dir, 1, v)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s", store.ErrExists, p.Path)
	}
	return err
}

func (s *Store) Latest(_ context.Context, path string) (store.Version, error) {
	dir, err := s.PageDir(path)
	if err != nil {
		return store.Version{}, err
	}
	n, err := LastVersion(dir)
	if err != nil {
		return store.Version{}, err
	}
	if n == 0 {
		return store.Version{}, fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	return ReadVersion(dir, n)
}

func (s *Store) First(_ context.Context, path string) (store.Version, error) {
	dir, err := s.PageDir(path)
	if err != nil {
		return store.Version{}, err
	}
	v, err := ReadVersion(dir, 1)
	if errors.Is(err, fs.ErrNotExist) {
		return v, fmt.Errorf("%w: %s", store.ErrNotFound, path)
	}
	return v, err
}

func (s *Store) List(_ context.Context) ([]store.Summary, error) {
	var rows []store.Summary
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := make(map[string]listed, len(s.rows))
	dirs := []string{}
	err := s.list(filepath.Join(s.base(), "pages"), &rows, seen, &dirs)
	s.rows, s.dirs = seen, dirs
	if err != nil {
		s.dirs = nil
	}
	slices.SortFunc(rows, func(a, b store.Summary) int { return strings.Compare(a.Path, b.Path) })
	return rows, err
}

// ListUnder is List for the pages under prefix. It merges what it read into the per-file
// memo, and leaves dirs alone: Stamp vouches only for a full List.
func (s *Store) ListUnder(_ context.Context, prefix string) ([]store.Summary, error) {
	if !fs.ValidPath(strings.TrimSuffix(prefix, "/")) {
		return nil, fmt.Errorf("filestore: invalid prefix %q", prefix)
	}
	var rows []store.Summary
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]listed{}
	var dirs []string
	err := s.list(filepath.Join(s.base(), "pages", filepath.FromSlash(prefix)), &rows, seen, &dirs)
	if s.rows == nil {
		s.rows = map[string]listed{}
	}
	for f, l := range seen {
		s.rows[f] = l
	}
	slices.SortFunc(rows, func(a, b store.Summary) int { return strings.Compare(a.Path, b.Path) })
	return rows, err
}

// Names is the names of the directories directly under prefix, sorted: one ReadDir.
// A directory that holds no page is kept: Names reads no page. The caller that needs
// only cards (eventlog's resolveScoped) drops the empty ones with ListUnder.
func (s *Store) Names(_ context.Context, prefix string) ([]string, error) {
	if !fs.ValidPath(strings.TrimSuffix(prefix, "/")) {
		return nil, fmt.Errorf("filestore: invalid prefix %q", prefix)
	}
	entries, err := os.ReadDir(filepath.Join(s.base(), "pages", filepath.FromSlash(prefix)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// list adds the row of the page in dir, if dir is one, and of every page below it. A
// version file is read only when it is not the file an earlier List read: versions are
// written once, so the same inode with the same size and mtime holds the same bytes.
func (s *Store) list(dir string, rows *[]store.Summary, seen map[string]listed, dirs *[]string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var last fs.DirEntry
	holds := false
	for _, e := range entries {
		if e.IsDir() {
			holds = true
			if err := s.list(filepath.Join(dir, e.Name()), rows, seen, dirs); err != nil {
				return err
			}
		} else if versionName.MatchString(e.Name()) {
			last = e // ReadDir sorts by name, and the names are zero-padded
		}
	}
	if holds || last == nil {
		*dirs = append(*dirs, dir)
	}
	if last == nil {
		return nil
	}
	file := filepath.Join(dir, last.Name())
	fi, err := last.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	was, ok := s.rows[file]
	if !ok || !os.SameFile(was.file, fi) || was.file.Size() != fi.Size() || !was.file.ModTime().Equal(fi.ModTime()) {
		var v store.Version
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil {
			err = json.Unmarshal(data, &v)
		}
		if err != nil {
			return err
		}
		was = listed{fi, store.Summary{Path: v.Path, Title: v.Title, Kind: v.Kind, Tier: v.Tier, UpdatedAt: v.UpdatedAt}}
	}
	seen[file] = was
	*rows = append(*rows, was.row)
	return nil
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

// Link creates version n of the page in dir; fs.ErrExist when it is already there.
func (s *Store) Link(dir string, n int, v store.Version) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := linkfile.Create(filepath.Join(s.base(), "tmp"), VersionPath(dir, n), data); err != nil {
		return err
	}
	return syncUp(dir, filepath.Dir(s.Root))
}

// syncUp puts the entries of dir, and of each directory above it up to top, on the
// disk. Syncing a file does not sync its name: without this a power cut can take away a
// version whose writer was told it is stored. All of them, not only those this write
// made: another process may have just made one and not synced it yet.
func syncUp(dir, top string) error {
	for {
		if err := syncDir(dir); err != nil {
			return err
		}
		up := filepath.Dir(dir)
		if dir == top || up == dir {
			return nil
		}
		dir = up
	}
}

// syncDir is a variable for the test: no test can cut the power.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = errors.Join(d.Sync(), d.Close())
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		return nil // a file system that cannot sync a directory
	}
	return err
}

// VersionPath is the file of version n of the page in dir.
func VersionPath(dir string, n int) string { return filepath.Join(dir, fmt.Sprintf("v%06d.json", n)) }

// LastVersion returns the highest version number in dir, 0 when there is none.
func LastVersion(dir string) (int, error) {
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

// ReadVersion reads version n of the page in dir.
func ReadVersion(dir string, n int) (store.Version, error) {
	var v store.Version
	data, err := os.ReadFile(VersionPath(dir, n))
	if err != nil {
		return v, err
	}
	return v, json.Unmarshal(data, &v)
}

// Title is what ai-memory takes as a page's title: its first "# " heading.
func Title(body string) string {
	for line := range strings.Lines(body) {
		if h, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(h)
		}
	}
	return ""
}

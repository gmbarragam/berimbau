// Package sqlitestore is store.Pages in one SQLite file, behaving like ai-memory:
// create-only pages, and the versions kept when something else overwrites one.
package sqlitestore

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

// FileName is the database in Root. SQLite keeps two more files beside it, -wal and -shm.
const FileName = "board.db"

// Store keeps every version of every page as a row of <Root>/board.db. Two Store values
// on one root with different Authors act as two people. Reading creates nothing: a board
// with no database has no pages.
type Store struct {
	Root     string
	Author   string              // stamped on every version
	Now      func() time.Time    // nil means time.Now
	Scrub    func(string) string // nil in prod; tests plug page.Scrub to behave like the server
	PageSize int                 // rows per Changed batch; 0 means 100

	mu   sync.Mutex
	db   *sql.DB
	file os.FileInfo // what db has open

	writes struct {
		sync.Mutex
		waiting []*write
		busy    bool // a caller of Create is committing, and takes the waiting ones next
	}
}

// write is one page on its way to the disk. err is set before done is closed.
type write struct {
	page store.NewPage
	err  error
	done chan struct{}
}

var (
	_ store.Pages         = (*Store)(nil)
	_ store.Stamper       = (*Store)(nil)
	_ store.Scoper        = (*Store)(nil)
	_ store.ClosedChecker = (*Store)(nil)
)

// schemaVersion is the file's user_version. A berimbau refuses any other.
const schemaVersion = 1

// body is last: SQLite reads a row from its start, so a List reads no body. seq is never
// used twice, not even after a delete, which is what makes a check of it tell the truth.
const schema = `
create table version (
	seq     integer primary key autoincrement,
	path    text    not null,
	n       integer not null,
	id      text    not null,
	title   text    not null,
	kind    text    not null,
	tier    text    not null,
	pinned  integer not null,
	author  text    not null,
	created integer not null,
	updated integer not null,
	body    text    not null,
	unique (path, n)
);
pragma user_version = 1;`

// dsn opens file with every commit on the disk before it returns: synchronous(full) in
// WAL mode, and fullfsync for macOS, where a plain fsync stops at the drive's cache.
func dsn(file string, pragmas ...string) string {
	q := url.Values{"_txlock": {"immediate"}}
	for _, p := range append([]string{"busy_timeout(10000)", "synchronous(full)", "fullfsync(1)"}, pragmas...) {
		q.Add("_pragma", p)
	}
	return (&url.URL{Scheme: "file", OmitHost: true, Path: file, RawQuery: q.Encode()}).String()
}

// open returns the database, or nil when there is none. It opens the file again when
// another one took its place, as after a restore: serve keeps a Store for days.
func (s *Store) open(ctx context.Context) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.Root, FileName)
	file, err := os.Stat(path)
	if s.db != nil {
		if err == nil && os.SameFile(file, s.file) {
			return s.db, nil
		}
		s.db.Close()
		s.db = nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := localDisk(s.Root); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite has one writer, and waits for it by polling
	var version int
	if err := db.QueryRowContext(ctx, `pragma user_version`).Scan(&version); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", path, err), db.Close())
	}
	if version != schemaVersion {
		return nil, errors.Join(fmt.Errorf("%s has format %d and this berimbau reads %d", path, version, schemaVersion), db.Close())
	}
	s.db, s.file = db, file
	return db, nil
}

// openOrCreate is open for a write.
func (s *Store) openOrCreate(ctx context.Context) (*sql.DB, error) {
	db, err := s.open(ctx)
	if db != nil || err != nil {
		return db, err
	}
	if err := create(ctx, s.Root); err != nil {
		return nil, err
	}
	return s.open(ctx)
}

// create makes a whole database aside and links it into place, so no process ever opens
// one without its table or its journal mode. Of several creators one wins.
func create(ctx context.Context, root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if err := localDisk(root); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(root, "new-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, FileName)
	db, err := sql.Open("sqlite", dsn(path, "journal_mode(wal)"))
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, schema)
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil { // SQLite gives -wal and -shm the same
		return err
	}
	if err := os.Link(path, filepath.Join(root, FileName)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return filestore.SyncUp(root, filepath.Dir(root))
}

// Create adds version 1 of p's page: the key (path, n) lets one writer win. It returns
// when the page is on the disk. A commit costs a wait for the disk whatever it holds, so
// the calls that come during one share the next.
func (s *Store) Create(ctx context.Context, p store.NewPage) error {
	if p.Path == "." || !fs.ValidPath(p.Path) {
		return fmt.Errorf("sqlitestore: invalid page path %q", p.Path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w := &write{page: p, done: make(chan struct{})}
	s.writes.Lock()
	s.writes.waiting = append(s.writes.waiting, w)
	if s.writes.busy {
		s.writes.Unlock()
		<-w.done
		return w.err
	}
	s.writes.busy = true
	for len(s.writes.waiting) > 0 {
		batch := s.writes.waiting
		s.writes.waiting = nil
		s.writes.Unlock()
		s.commit(context.WithoutCancel(ctx), batch) // the others' pages too: not this caller's to cancel
		s.writes.Lock()
	}
	s.writes.busy = false
	s.writes.Unlock()
	return w.err
}

// commit writes batch in one transaction and tells each write how it went. A page that is
// already there fails alone; any other failure is everyone's, and nothing is written.
func (s *Store) commit(ctx context.Context, batch []*write) {
	err := s.insert(ctx, batch)
	for _, w := range batch {
		if err != nil {
			w.err = err
		}
		close(w.done)
	}
}

func (s *Store) insert(ctx context.Context, batch []*write) error {
	db, err := s.openOrCreate(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	at := now().UnixNano()
	for _, w := range batch {
		p, body := w.page, w.page.Body
		if s.Scrub != nil {
			body = s.Scrub(body)
		}
		_, err := tx.ExecContext(ctx, `insert into version (path, n, id, title, kind, tier, pinned, author, created, updated, body)
			values (?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.Path, rand.Text(), filestore.Title(body), p.Kind, p.Tier, p.Pinned, s.Author, at, at, body)
		if e, ok := errors.AsType[*sqlite.Error](err); ok && e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE {
			w.err = fmt.Errorf("%w: %s", store.ErrExists, p.Path)
		} else if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Latest(ctx context.Context, path string) (store.Version, error) {
	return s.version(ctx, path, `order by n desc limit 1`)
}

func (s *Store) First(ctx context.Context, path string) (store.Version, error) {
	return s.version(ctx, path, `and n = 1`)
}

// version reads the version of path that which picks.
func (s *Store) version(ctx context.Context, path, which string) (store.Version, error) {
	db, err := s.open(ctx)
	if err != nil {
		return store.Version{}, err
	}
	missing := fmt.Errorf("%w: %s", store.ErrNotFound, path)
	if db == nil {
		return store.Version{}, missing
	}
	v := store.Version{Path: path}
	var created, updated int64
	err = db.QueryRowContext(ctx, `select id, title, kind, tier, pinned, author, created, updated, body,
		coalesce((select p.id from version p where p.path = v.path and p.n = v.n - 1), '')
		from version v where path = ? `+which, path).
		Scan(&v.ID, &v.Title, &v.Kind, &v.Tier, &v.Pinned, &v.Author, &created, &updated, &v.Body, &v.Supersedes)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Version{}, missing
	}
	if err != nil {
		return store.Version{}, err
	}
	v.CreatedAt, v.UpdatedAt = time.Unix(0, created), time.Unix(0, updated)
	return v, nil
}

// latestOnly keeps the last version of each page of version v.
const latestOnly = `not exists (select 1 from version later where later.path = v.path and later.n > v.n)`

func (s *Store) List(ctx context.Context) ([]store.Summary, error) {
	return s.rows(ctx, `order by path`)
}

func (s *Store) ListUnder(ctx context.Context, prefix string) ([]store.Summary, error) {
	from, to, err := under(prefix)
	if err != nil {
		return nil, err
	}
	return s.rows(ctx, `and path > ? and path < ? order by path`, from, to)
}

// under is the open range of the paths below prefix: "0" is the byte after "/".
func under(prefix string) (from, to string, err error) {
	dir := strings.TrimSuffix(prefix, "/")
	if !fs.ValidPath(dir) {
		return "", "", fmt.Errorf("sqlitestore: invalid prefix %q", prefix)
	}
	return dir + "/", dir + "0", nil
}

// rows is the latest version of the pages that rest picks, in its order.
func (s *Store) rows(ctx context.Context, rest string, args ...any) ([]store.Summary, error) {
	db, err := s.open(ctx)
	if db == nil || err != nil {
		return nil, err
	}
	found, err := db.QueryContext(ctx, `select path, title, kind, tier, updated from version v where `+latestOnly+` `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var rows []store.Summary
	for found.Next() {
		var r store.Summary
		var updated int64
		if err := found.Scan(&r.Path, &r.Title, &r.Kind, &r.Tier, &updated); err != nil {
			return nil, err
		}
		r.UpdatedAt = time.Unix(0, updated)
		rows = append(rows, r)
	}
	return rows, found.Err()
}

func (s *Store) Names(ctx context.Context, prefix string) ([]string, error) {
	from, to, err := under(prefix)
	if err != nil {
		return nil, err
	}
	db, err := s.open(ctx)
	if db == nil || err != nil {
		return nil, err
	}
	found, err := db.QueryContext(ctx, `select distinct substr(rest, 1, instr(rest || '/', '/') - 1)
		from (select substr(path, length(?1) + 1) as rest from version where path > ?1 and path < ?2)`, from, to)
	if err != nil {
		return nil, err
	}
	defer found.Close()
	var names []string
	for found.Next() {
		var name string
		if err := found.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, found.Err()
}

// Stamp changes with every row added or removed.
func (s *Store) Stamp(ctx context.Context) (string, bool, error) {
	return s.check(ctx, `true`)
}

func (s *Store) ClosedCheck(ctx context.Context, card string, _ []store.Summary) (string, bool, error) {
	from, to, err := under("cards/" + card)
	if err != nil {
		return "", false, err
	}
	return s.check(ctx, `path > ? and path < ?`, from, to)
}

// check is the last seq and the number of the rows that where picks.
func (s *Store) check(ctx context.Context, where string, args ...any) (string, bool, error) {
	db, err := s.open(ctx)
	if db == nil || err != nil {
		return "", false, err
	}
	var last, count int64
	if err := db.QueryRowContext(ctx, `select coalesce(max(seq), 0), count(*) from version where `+where, args...).Scan(&last, &count); err != nil {
		return "", false, err
	}
	return fmt.Sprintf("%d %d", last, count), true, nil
}

// Changed returns rows with UpdatedAt >= since in (UpdatedAt, Path) order. The cursor is
// "<unix nanoseconds>|<path>" of the last row returned.
func (s *Store) Changed(ctx context.Context, since time.Time, cursor string) ([]store.Summary, string, error) {
	at, path := since.UnixNano(), ""
	if cursor != "" {
		ts, after, ok := strings.Cut(cursor, "|")
		n, err := strconv.ParseInt(ts, 10, 64)
		if !ok || err != nil {
			return nil, "", fmt.Errorf("sqlitestore: bad cursor %q", cursor)
		}
		at, path = n, after
	}
	size := cmp.Or(s.PageSize, 100)
	rows, err := s.rows(ctx, `and (updated, path) > (?, ?) order by updated, path limit ?`, at, path, size+1)
	if err != nil || len(rows) <= size {
		return rows, "", err
	}
	last := rows[size-1]
	return rows[:size], fmt.Sprintf("%d|%s", last.UpdatedAt.UnixNano(), last.Path), nil
}

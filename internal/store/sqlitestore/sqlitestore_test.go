package sqlitestore_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/page"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/sqlitestore"
	"berimbau/internal/store/storetest"
)

var ctx = context.Background()

// tamperer is a Store with what berimbau never does to a page, done as another program
// would: on a connection of its own.
type tamperer struct{ *sqlitestore.Store }

// storetest.Run skips the tamper tests without these, so a drift must not compile.
var _ interface {
	store.Pages
	Overwrite(path, body string) error
	Delete(path string) error
} = tamperer{}

func (s tamperer) exec(query string, args ...any) error {
	db, err := sql.Open("sqlite", filepath.Join(s.Root, sqlitestore.FileName))
	if err != nil {
		return err
	}
	res, err := db.Exec(query, args...)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = store.ErrNotFound
		}
	}
	return errors.Join(err, db.Close())
}

func (s tamperer) Overwrite(path, body string) error {
	body = s.Scrub(body)
	return s.exec(`insert into version (path, n, id, title, kind, tier, pinned, author, created, updated, body)
		select path, n + 1, ?, ?, kind, tier, pinned, ?, created, ?, ? from version where path = ? order by n desc limit 1`,
		rand.Text(), filestore.Title(body), s.Author, time.Now().UnixNano(), body, path)
}

func (s tamperer) Delete(path string) error {
	return s.exec(`delete from version where path = ?`, path)
}

func TestConformance(t *testing.T) {
	storetest.Run(t, storetest.Harness{
		NewBacking: func(t *testing.T) string { return t.TempDir() },
		Open: func(root, author string) store.Pages {
			return tamperer{&sqlitestore.Store{Root: root, Author: author, Scrub: page.Scrub, PageSize: 2}}
		},
		Authors: [2]string{"github:alice", "github:bob"},
	})
}

func create(t *testing.T, s store.Pages, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := s.Create(ctx, store.NewPage{Path: p, Body: "# " + p + "\n", Kind: "fact", Tier: "semantic"}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSameAnswersAsTheFileStore: the two local stores, given the same pages at the same
// times, list and name them the same, so a board may move between them.
func TestSameAnswersAsTheFileStore(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	clock := func() func() time.Time {
		now := at
		return func() time.Time { now = now.Add(time.Second); return now }
	}
	stores := []interface {
		store.Pages
		store.Scoper
	}{
		&filestore.Store{Root: t.TempDir(), Author: "a", Now: clock(), PageSize: 3},
		&sqlitestore.Store{Root: t.TempDir(), Author: "a", Now: clock(), PageSize: 3},
	}
	answers := make([]map[string]string, len(stores))
	for i, s := range stores {
		answers[i] = map[string]string{}
		answer := func(question string, got any, err error) {
			answers[i][question] = fmt.Sprintf("%+v %v", got, err)
		}
		ask := func(when string) {
			rows, err := s.List(ctx)
			answer(when+"List", rows, err)
			for _, prefix := range []string{"cards/", "cards/a1/", "cards/a1/events/", "cards/a1/claims/", "cards/a/", "cards/zz/", "board/"} {
				rows, err := s.ListUnder(ctx, prefix)
				answer(when+"ListUnder "+prefix, rows, err)
				names, err := s.Names(ctx, prefix)
				answer(when+"Names "+prefix, names, err)
			}
		}
		ask("empty ")
		create(t, s, "cards/b1/events/e2.md", "cards/b1/events/e1.md", "cards/a1/events/e3.md", "cards/a1-x/events/e4.md",
			"cards/a1/claims/s-1.md", "cards/a10/events/e5.md", "board/events/x1.md", "cards/ação/events/é.md")
		ask("")
		var cursors int
		for cursor := ""; cursors == 0 || cursor != ""; cursors++ {
			rows, next, err := s.Changed(ctx, at.Add(2*time.Second), cursor)
			answer(fmt.Sprintf("Changed %d", cursors), rows, err)
			cursor = next
		}
		for _, bad := range []string{"", ".", "/", "../x"} {
			if err := s.Create(ctx, store.NewPage{Path: bad}); err == nil {
				t.Errorf("%T: a page was created at %q", s, bad)
			}
		}
	}
	for question, want := range answers[0] {
		if got := answers[1][question]; got != want {
			t.Errorf("%s:\nfiles  %s\nsqlite %s", question, want, got)
		}
	}
	if len(answers[0]) != len(answers[1]) {
		t.Errorf("%d answers and %d", len(answers[0]), len(answers[1]))
	}
}

// TestStampSeesADeleteAndACreate: the number of rows is the same before and after, and
// the last row removed must not lend its number to the next.
func TestStampSeesADeleteAndACreate(t *testing.T) {
	s := &sqlitestore.Store{Root: t.TempDir(), Author: "a"}
	create(t, s, "cards/a/events/1.md", "cards/b/events/1.md", "cards/a/events/2.md")
	checks := func() (all, a, b string) {
		t.Helper()
		var oks [3]bool
		var errs [3]error
		all, oks[0], errs[0] = s.Stamp(ctx)
		a, oks[1], errs[1] = s.ClosedCheck(ctx, "a", nil)
		b, oks[2], errs[2] = s.ClosedCheck(ctx, "b", nil)
		if oks != [3]bool{true, true, true} || errors.Join(errs[:]...) != nil {
			t.Fatal(oks, errs)
		}
		return all, a, b
	}
	all, a, b := checks()
	if err := (tamperer{s}).Delete("cards/a/events/2.md"); err != nil {
		t.Fatal(err)
	}
	create(t, s, "cards/a/events/2.md")
	all2, a2, b2 := checks()
	if all2 == all || a2 == a || b2 != b {
		t.Errorf("all %q then %q, a %q then %q, b %q then %q", all, all2, a, a2, b, b2)
	}
}

// TestCreatesTogether: the pages that come while a commit waits for the disk share the
// next one, and each caller gets its own answer.
func TestCreatesTogether(t *testing.T) {
	const pages = 8
	s := &sqlitestore.Store{Root: t.TempDir()}
	create(t, s, "0.md")
	another, err := sql.Open("sqlite", filepath.Join(s.Root, sqlitestore.FileName)+"?_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer another.Close()
	writing, err := another.Begin() // the first commit waits for this writer
	if err != nil {
		t.Fatal(err)
	}
	var created, exists atomic.Int64
	var callers sync.WaitGroup
	for i := range 2 * pages { // each page is tried twice
		callers.Go(func() {
			switch err := s.Create(ctx, store.NewPage{Path: fmt.Sprintf("%d.md", 1+i%pages)}); {
			case err == nil:
				created.Add(1)
			case errors.Is(err, store.ErrExists):
				exists.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	for deadline := time.Now().Add(5 * time.Second); sqlitestore.Waiting(s) < 2*pages-1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d calls wait, want %d", sqlitestore.Waiting(s), 2*pages-1)
		}
	}
	if err := writing.Rollback(); err != nil {
		t.Fatal(err)
	}
	callers.Wait()
	rows, err := s.List(ctx)
	if err != nil || len(rows) != pages+1 || created.Load() != pages || exists.Load() != pages {
		t.Errorf("%d rows, %v; %d created and %d exist, want %d of each", len(rows), err, created.Load(), exists.Load(), pages)
	}
	commits := map[time.Time]bool{} // the pages of one commit have its time
	for _, r := range rows {
		commits[r.UpdatedAt] = true
	}
	if len(commits) != 3 { // the page before, the first call, the calls that waited
		t.Errorf("%d commits, want 3", len(commits))
	}
}

func TestReadingCreatesNothing(t *testing.T) {
	s := &sqlitestore.Store{Root: filepath.Join(t.TempDir(), "store")}
	if rows, err := s.List(ctx); err != nil || len(rows) != 0 {
		t.Errorf("List: %v, %v", rows, err)
	}
	if _, err := s.Latest(ctx, "a.md"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Latest: %v", err)
	}
	if _, ok, err := s.Stamp(ctx); ok || err != nil {
		t.Errorf("Stamp: %v, %v", ok, err)
	}
	if _, err := os.Stat(s.Root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the root: %v", err)
	}
}

// TestFollowsAReplacedFile: serve keeps a Store open for days, and must not go on
// reading and writing a database a person moved away.
func TestFollowsAReplacedFile(t *testing.T) {
	for _, readBetween := range []bool{true, false} {
		root, other := t.TempDir(), t.TempDir()
		s := &sqlitestore.Store{Root: root}
		create(t, s, "old.md")
		create(t, &sqlitestore.Store{Root: other}, "new.md")
		files, err := filepath.Glob(filepath.Join(root, sqlitestore.FileName+"*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if err := os.Remove(f); err != nil {
				t.Fatal(err)
			}
		}
		if readBetween {
			if rows, err := s.List(ctx); err != nil || len(rows) != 0 {
				t.Errorf("after the file went: %v, %v", rows, err)
			}
		}
		if err := os.CopyFS(root, os.DirFS(other)); err != nil {
			t.Fatal(err)
		}
		create(t, s, "newer.md")
		rows, err := s.List(ctx)
		var got []string
		for _, r := range rows {
			got = append(got, r.Path)
		}
		if err != nil || !slices.Equal(got, []string{"new.md", "newer.md"}) {
			t.Errorf("after another came, read between %v: %v, %v", readBetween, got, err)
		}
	}
}

// TestListShowsAnOverwrite: the cache finds a tampered page by the time its row moved to.
func TestListShowsAnOverwrite(t *testing.T) {
	s := tamperer{&sqlitestore.Store{Root: t.TempDir(), Scrub: page.Scrub}}
	create(t, s, "cards/a/events/1.md")
	if err := s.Overwrite("cards/a/events/1.md", "# Another\n"); err != nil {
		t.Fatal(err)
	}
	v, err := s.Latest(ctx, "cards/a/events/1.md")
	if err != nil || v.Title != "Another" || v.Supersedes == "" {
		t.Fatalf("Latest: %+v, %v", v, err)
	}
	want := []store.Summary{{Path: v.Path, Title: v.Title, Kind: v.Kind, Tier: v.Tier, UpdatedAt: v.UpdatedAt}}
	rows, err := s.List(ctx)
	under, err2 := s.ListUnder(ctx, "cards/a/")
	if !slices.Equal(rows, want) || !slices.Equal(under, want) || err != nil || err2 != nil {
		t.Errorf("List %v, ListUnder %v, want %v; %v, %v", rows, under, want, err, err2)
	}
}

func TestTheFileIsItsOwners(t *testing.T) {
	root := filepath.Join(t.TempDir(), "a b?c#d%20")
	create(t, &sqlitestore.Store{Root: root}, "a.md")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		if info, err := e.Info(); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", e.Name(), info.Mode(), err)
		}
	}
	if want := []string{"board.db", "board.db-shm", "board.db-wal"}; !slices.Equal(names, want) {
		t.Errorf("%v, want %v", names, want)
	}
}

func TestRefusesAnotherFormat(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		spoil      func(s tamperer) error
	}{
		{"a newer one", "has format 2 and this berimbau reads 1", func(s tamperer) error { return s.pragma("user_version = 2") }},
		{"not a database", "not a database", func(s tamperer) error {
			return os.WriteFile(filepath.Join(s.Root, sqlitestore.FileName), []byte(strings.Repeat("text ", 1000)), 0o600)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := tc.spoil(tamperer{&sqlitestore.Store{Root: root}}); err != nil {
				t.Fatal(err)
			}
			s := &sqlitestore.Store{Root: root}
			_, listErr := s.List(ctx)
			createErr := s.Create(ctx, store.NewPage{Path: "a.md"})
			for _, err := range []error{listErr, createErr} {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error %v, want %q", err, tc.want)
				}
			}
		})
	}
}

func (s tamperer) pragma(set string) error {
	db, err := sql.Open("sqlite", filepath.Join(s.Root, sqlitestore.FileName))
	if err != nil {
		return err
	}
	_, err = db.Exec("pragma " + set)
	return errors.Join(err, db.Close())
}

// TestEveryCommitReachesTheDisk: what the connection of a Store is set to.
func TestEveryCommitReachesTheDisk(t *testing.T) {
	s := &sqlitestore.Store{Root: t.TempDir()}
	create(t, s, "a.md")
	got := sqlitestore.Pragmas(t, s, "journal_mode", "synchronous", "fullfsync")
	if want := []string{"wal", "2", "1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("journal_mode, synchronous, fullfsync = %v, want %v", got, want)
	}
}

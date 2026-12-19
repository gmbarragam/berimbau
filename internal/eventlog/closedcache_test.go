package eventlog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/filestore/filestoretest"
)

// view is the fold these tests use: a card is closed when its last record is a cancel.
type view struct {
	Card string
	N    int
	Head string
}

func testFold() eventlog.Fold {
	return eventlog.Fold{Version: "test", Closed: func(h eventlog.History) (json.RawMessage, bool) {
		b, _ := json.Marshal(viewOf(h))
		return b, len(h.Records) > 0 && h.Records[len(h.Records)-1].Kind == event.Cancelled
	}}
}

func viewOf(h eventlog.History) view {
	v := view{Card: h.Card, N: len(h.Records)}
	if v.N > 0 {
		v.Head = h.Records[v.N-1].ID
	}
	return v
}

// readAll is the fold of every card as one string each, and which cards came from the file.
func readAll(t *testing.T, l *eventlog.Log) (map[string]string, map[string]bool) {
	t.Helper()
	snap, err := l.SnapshotFolded(ctx, testFold())
	must(t, err)
	out, served := map[string]string{}, map[string]bool{}
	for _, fc := range snap.Cards {
		if fc.Cached != nil {
			out[fc.Card], served[fc.Card] = string(fc.Cached), true
			continue
		}
		b, _ := json.Marshal(viewOf(fc.History))
		out[fc.Card] = string(b)
	}
	return out, served
}

// age sets every mtime under root to ago before now, so the check trusts them.
func age(t *testing.T, root string, ago time.Duration) {
	t.Helper()
	at := time.Now().Add(-ago)
	must(t, filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	}))
}

type rig struct {
	t      *testing.T
	alice  *filestoretest.Store
	bob    *filestoretest.Store
	l      *eventlog.Log
	closed *eventlog.Closed
	ids    []string
}

// newRig has n closed cards (created, then cancelled), aged, and a log with a Closed file.
func newRig(t *testing.T, n int) *rig {
	alice, bob := people(t)
	l := newLog(alice, engine)
	r := &rig{t: t, alice: alice, bob: bob, l: l, closed: &eventlog.Closed{Path: filepath.Join(t.TempDir(), "cache", "closed.json")}}
	l.Closed = r.closed
	for range n {
		c := newCard(t, l)
		must(t, l.Append(ctx, l.NewEvent(c.ID, c.ID, event.Cancelled, "plan", nil, event.CancelledData{}, nil)))
		r.ids = append(r.ids, c.ID)
	}
	age(t, alice.Root, 3*time.Hour)
	return r
}

// ageCard ages one card's directories to a time no other has had, so what changed there
// looks changed, and the rest of the board is as it was.
func (r *rig) ageCard(id string) {
	r.t.Helper()
	dir, err := r.alice.PageDir("cards/" + id + "/events/x")
	must(r.t, err)
	age(r.t, filepath.Dir(filepath.Dir(dir)), 2*time.Hour)
}

// full is the read with no Closed: what main reads.
func (r *rig) full() map[string]string {
	got, _ := readAll(r.t, &eventlog.Log{Pages: r.l.Pages})
	return got
}

// same fails unless the read through the file equals the full read, and returns which cards it served.
func (r *rig) same() map[string]bool {
	r.t.Helper()
	got, served := readAll(r.t, r.l)
	if want := r.full(); !equalMaps(got, want) {
		r.t.Fatalf("read through the file:\n%v\nfull read:\n%v", got, want)
	}
	return served
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func (r *rig) warm() {
	r.t.Helper()
	if served := r.same(); len(served) != 0 {
		r.t.Fatalf("a cold read served %v", served)
	}
	if got := r.entries(); got != len(r.ids) {
		r.t.Fatalf("warm file has %d entries, want %d", got, len(r.ids))
	}
}

// entries is how many cards the file on disk holds, -1 when it is absent or not a file of "test".
func (r *rig) entries() int {
	data, err := os.ReadFile(r.closed.Path)
	if err != nil {
		return -1
	}
	var f struct {
		Fold    string
		Entries map[string]json.RawMessage
	}
	if json.Unmarshal(data, &f) != nil || f.Fold != "test" {
		return -1
	}
	return len(f.Entries)
}

// reload is a new process's Closed on the same file.
func (r *rig) reload() { r.l.Closed = &eventlog.Closed{Path: r.closed.Path} }

func TestClosedNewEventFromOtherProcess(t *testing.T) {
	r := newRig(t, 3)
	r.warm()
	r.reload()
	before := r.full()[r.ids[0]]
	bl := newLog(r.bob, engine)
	must(t, bl.Append(ctx, bl.NewEvent(r.ids[0], r.ids[0], event.Moved, "build", nil, event.MovedData{From: "plan", To: "build"}, nil)))
	r.ageCard(r.ids[0])
	got, served := readAll(t, r.l)
	if got[r.ids[0]] == before || served[r.ids[0]] || !served[r.ids[1]] {
		t.Errorf("new event not seen at once, or others not served: %v %v", got, served)
	}
	r.same()
}

func TestClosedPageOverwritten(t *testing.T) {
	r := newRig(t, 2)
	r.warm()
	r.reload()
	must(t, r.bob.Overwrite(page.EventPath(r.ids[0], r.ids[0]), "# forged\n"))
	r.ageCard(r.ids[0])
	if served := r.same(); served[r.ids[0]] || !served[r.ids[1]] {
		t.Errorf("served %v", served)
	}
}

func TestClosedV1ChangedInPlace(t *testing.T) {
	r := newRig(t, 2)
	r.warm()
	r.reload()
	dir, err := r.alice.PageDir(page.EventPath(r.ids[0], r.ids[0]))
	must(t, err)
	file := filepath.Join(dir, "v000001.json")
	fi, err := os.Stat(file)
	must(t, err)
	data, err := os.ReadFile(file)
	must(t, err)
	must(t, os.WriteFile(file, append(data, ' '), 0o644))
	must(t, os.Chtimes(file, fi.ModTime(), fi.ModTime())) // the directory is untouched too
	if served := r.same(); served[r.ids[0]] || !served[r.ids[1]] {
		t.Errorf("served %v", served)
	}
}

func TestClosedPageDeleted(t *testing.T) {
	r := newRig(t, 2)
	r.warm()
	r.reload()
	must(t, r.bob.Delete(page.EventPath(r.ids[0], r.ids[0])))
	r.ageCard(r.ids[0])
	if served := r.same(); served[r.ids[0]] || !served[r.ids[1]] {
		t.Errorf("served %v", served)
	}
}

func TestClosedPageUndecodable(t *testing.T) {
	r := newRig(t, 2)
	must(t, r.alice.Create(ctx, store.NewPage{Path: page.EventPath(r.ids[0], r.l.IDs.New(r.ids[0])), Body: "junk"}))
	age(t, r.alice.Root, 3*time.Hour)
	r.same()
	if got := r.entries(); got != 1 {
		t.Errorf("%d entries, want 1: the card with a skipped page gets none", got)
	}
}

func TestClosedClaimAdded(t *testing.T) {
	r := newRig(t, 2)
	r.warm()
	r.reload()
	run := r.l.IDs.New(r.ids[0])
	e := r.l.NewEvent(r.ids[0], r.ids[0], event.Claimed, "plan", &run, event.ClaimedData{Slot: "s", Agent: "a"}, nil)
	if created, err := r.l.Claim(ctx, e); err != nil || !created {
		t.Fatalf("claim: %v %v", created, err)
	}
	r.ageCard(r.ids[0])
	if served := r.same(); served[r.ids[0]] || !served[r.ids[1]] {
		t.Errorf("served %v", served)
	}
}

func TestClosedCardReopenedByBack(t *testing.T) {
	r := newRig(t, 2)
	r.warm()
	r.reload()
	head := readHead(t, r.l, r.ids[0])
	must(t, r.l.Append(ctx, r.l.NewEvent(r.ids[0], head, event.Moved, "plan", nil, event.MovedData{From: "plan", To: "plan"}, nil)))
	r.ageCard(r.ids[0])
	if served := r.same(); served[r.ids[0]] {
		t.Errorf("a reopened card is served from the file")
	}
	if got := r.entries(); got != 1 {
		t.Errorf("%d entries, want 1: the open card has none", got)
	}
}

func readHead(t *testing.T, l *eventlog.Log, card string) string {
	h, err := (&eventlog.Log{Pages: l.Pages}).Load(ctx, card)
	must(t, err)
	return h.Records[len(h.Records)-1].ID
}

func TestClosedEmptyCardDir(t *testing.T) {
	r := newRig(t, 1)
	dir, err := r.alice.PageDir("cards/01emptycard/events/x")
	must(t, err)
	must(t, os.MkdirAll(filepath.Dir(dir), 0o755))
	age(t, r.alice.Root, 3*time.Hour)
	r.warm()
}

func TestClosedFileOfOtherFold(t *testing.T) {
	r := newRig(t, 2)
	must(t, os.MkdirAll(filepath.Dir(r.closed.Path), 0o755))
	bogus := `{"fold":"other","entries":{"` + r.ids[0] + `":{"card":"` + r.ids[0] + `","check":"x","fold":"other","folded":"bogus"}}}`
	must(t, os.WriteFile(r.closed.Path, []byte(bogus), 0o644))
	if served := r.same(); len(served) != 0 {
		t.Errorf("served from a file of another fold: %v", served)
	}
	if r.entries() != 2 {
		t.Errorf("the file was not rewritten")
	}
}

func TestClosedGarbageFile(t *testing.T) {
	for _, junk := range []string{"", "not json", `{"fold":"test","entries":{"a":`, "null", `{"fold":"test"}`} {
		r := newRig(t, 2)
		must(t, os.MkdirAll(filepath.Dir(r.closed.Path), 0o755))
		must(t, os.WriteFile(r.closed.Path, []byte(junk), 0o644))
		r.warm()
	}
}

func TestClosedYoungDirNotWritten(t *testing.T) {
	r := newRig(t, 2)
	young := newCard(t, r.l)
	must(t, r.l.Append(ctx, r.l.NewEvent(young.ID, young.ID, event.Cancelled, "plan", nil, event.CancelledData{}, nil)))
	r.ids = append(r.ids, young.ID)
	r.same()
	if got := r.entries(); got != 2 {
		t.Errorf("%d entries, want 2: the card whose directories are younger than the slack gets none", got)
	}
	age(t, r.alice.Root, 3*time.Hour)
	r.same()
	if got := r.entries(); got != 3 {
		t.Errorf("%d entries, want 3 once the directories are older than the slack", got)
	}
}

func TestClosedTamperedOrSkippedNotWritten(t *testing.T) {
	r := newRig(t, 3)
	must(t, r.bob.Overwrite(page.EventPath(r.ids[0], r.ids[0]), "# forged\n"))
	must(t, r.alice.Create(ctx, store.NewPage{Path: page.EventPath(r.ids[1], r.l.IDs.New(r.ids[1])), Body: "junk"}))
	age(t, r.alice.Root, 3*time.Hour)
	r.same()
	if got := r.entries(); got != 1 {
		t.Errorf("%d entries, want 1", got)
	}
}

type countingPages struct {
	store.Pages
	mu   sync.Mutex
	read int
}

func (c *countingPages) Latest(ctx context.Context, path string) (store.Version, error) {
	c.mu.Lock()
	c.read++
	c.mu.Unlock()
	return c.Pages.Latest(ctx, path)
}

func TestClosedStoreWithoutCheckReadsFull(t *testing.T) {
	r := newRig(t, 2)
	r.l.Pages = struct{ store.Pages }{r.alice} // hides the check
	r.same()
	if _, err := os.Stat(r.closed.Path); err == nil {
		t.Errorf("a store with no check wrote the file")
	}
}

// rowsStore vouches with its rows alone, as ai-memory does; tweak edits what List returns.
type rowsStore struct {
	store.Pages
	tweak func([]store.Summary) []store.Summary
}

func (s *rowsStore) List(ctx context.Context) ([]store.Summary, error) {
	rows, err := s.Pages.List(ctx)
	if s.tweak != nil {
		rows = s.tweak(slices.Clone(rows))
	}
	return rows, err
}

func (s *rowsStore) ClosedCheck(_ context.Context, _ string, rows []store.Summary) (string, bool, error) {
	return store.RowsCheck(rows), true, nil
}

func TestClosedAiMemoryCheck(t *testing.T) {
	r := newRig(t, 3)
	rs := &rowsStore{Pages: r.alice}
	r.l.Pages = rs
	r.warm()
	if served := r.same(); len(served) != 3 {
		t.Fatalf("unchanged rows served %v", served)
	}
	first := page.EventPath(r.ids[0], r.ids[0])
	for name, tweak := range map[string]func([]store.Summary) []store.Summary{
		"updated at changed": func(rows []store.Summary) []store.Summary {
			for i := range rows {
				if rows[i].Path == first {
					rows[i].UpdatedAt = rows[i].UpdatedAt.Add(time.Second)
				}
			}
			return rows
		},
		"row gone": func(rows []store.Summary) []store.Summary {
			return slices.DeleteFunc(rows, func(s store.Summary) bool { return s.Path == first })
		},
	} {
		rs.tweak = tweak
		if served := r.same(); served[r.ids[0]] || !served[r.ids[1]] {
			t.Errorf("%s: served %v", name, served)
		}
		rs.tweak = nil
		r.warm2()
	}
	rs.tweak = nil
	must(t, r.alice.Create(ctx, store.NewPage{Path: page.EventPath(r.ids[0], r.l.IDs.New(r.ids[0])), Body: "junk"}))
	if served := r.same(); served[r.ids[0]] {
		t.Errorf("row added: served %v", served)
	}
}

// TestClosedMemoHeldCardsStayInFile: a process that reads twice, as serve and update do,
// takes the cards from its Memo the second time; they stay in the file, and a closed card
// the file lacks gets an entry.
func TestClosedMemoHeldCardsStayInFile(t *testing.T) {
	for name, wrap := range map[string]func(*rig){
		"stamped": func(*rig) {},
		"rows":    func(r *rig) { r.l.Pages = &rowsStore{Pages: r.alice} },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, 3)
			wrap(r)
			r.l.Memo = &eventlog.Memo{}
			r.warm()
			for range 2 {
				r.same()
				if got := r.entries(); got != 3 {
					t.Fatalf("a repeated read left %d entries, want 3", got)
				}
			}
			must(t, os.Remove(r.closed.Path))
			r.reload()
			r.same()
			if got := r.entries(); got != 3 {
				t.Fatalf("cards held by the Memo got %d entries, want 3", got)
			}
			r.l.Memo = nil // another process
			r.reload()
			if served := r.same(); len(served) != 3 {
				t.Errorf("another process was served %v, want all 3", served)
			}
		})
	}
}

// warm2 reads once so the file holds every card again.
func (r *rig) warm2() { r.same() }

// TestClosedTwoProcessesWriteFile: two test binaries write the file at once.
func TestClosedTwoProcessesWriteFile(t *testing.T) {
	r := newRig(t, 6)
	want, _ := json.Marshal(r.full())
	var outs [2]bytes.Buffer
	var cmds [2]*exec.Cmd
	for i := range cmds {
		cmds[i] = exec.Command(os.Args[0], "-test.run=^TestClosedChildProcess$")
		cmds[i].Env = append(os.Environ(), "CLOSED_CHILD_ROOT="+r.alice.Root, "CLOSED_CHILD_FILE="+r.closed.Path)
		cmds[i].Stdout = &outs[i]
		must(t, cmds[i].Start())
	}
	for i := range cmds {
		must(t, cmds[i].Wait())
	}
	for i := range outs {
		if !strings.Contains(outs[i].String(), "RESULT "+string(want)+"\n") {
			t.Errorf("process %d answered %q, want the full read %s", i, outs[i].String(), want)
		}
	}
	if r.entries() != 6 {
		t.Errorf("the file holds %d entries, want 6", r.entries())
	}
	if served := r.same(); len(served) != 6 {
		t.Errorf("a later read served %v", served)
	}
}

// TestClosedChildProcess is the other process of TestClosedTwoProcessesWriteFile; it does
// nothing under a plain run.
func TestClosedChildProcess(t *testing.T) {
	root, file := os.Getenv("CLOSED_CHILD_ROOT"), os.Getenv("CLOSED_CHILD_FILE")
	if root == "" {
		t.Skip("run by TestClosedTwoProcessesWriteFile")
	}
	s := &filestore.Store{Root: root, Workspace: "ws", Project: "proj", Author: "alice"}
	var last map[string]string
	for range 30 {
		l := &eventlog.Log{Pages: s, Closed: &eventlog.Closed{Path: file}}
		last, _ = readAll(t, l)
	}
	b, _ := json.Marshal(last)
	os.Stdout.WriteString("RESULT " + string(b) + "\n")
}

func TestClosedFileDeletedCostsOneFullRead(t *testing.T) {
	r := newRig(t, 3)
	r.warm()
	counter := &countingPages{Pages: r.alice}
	r.l.Pages = store.Forward(counter, r.alice)
	r.reload()
	readAll(t, r.l)
	if counter.read != 0 {
		t.Fatalf("a warm read fetched %d pages", counter.read)
	}
	must(t, os.Remove(r.closed.Path))
	r.reload()
	readAll(t, r.l)
	if counter.read != 6 {
		t.Errorf("after deleting the file a read fetched %d pages, want 6 (a full read)", counter.read)
	}
	if r.entries() != 3 {
		t.Errorf("the file was not rewritten")
	}
	counter.read = 0
	r.reload()
	readAll(t, r.l)
	if counter.read != 0 {
		t.Errorf("the rewritten file was not used: %d pages fetched", counter.read)
	}
}

func TestClosedNoCardsAndOneCard(t *testing.T) {
	r := newRig(t, 0)
	r.same()
	r = newRig(t, 1)
	r.warm()
	if served := r.same(); len(served) != 1 {
		t.Errorf("served %v", served)
	}
}

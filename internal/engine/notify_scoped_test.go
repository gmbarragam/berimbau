package engine_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/notify"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/filestore/filestoretest"
)

// bothDue is what is due under cur, read with and without the store's Scoper, which must
// agree. It returns the events and what the scoped read opened.
func (b *bench) bothDue(d engine.Deps, cur notify.Cursor) ([]engine.DueEvent, *scopeCounted) {
	b.t.Helper()
	full := d
	full.Pages = struct{ store.Pages }{d.Pages}
	want, err := engine.DueEvents(ctx, engine.Open(full), cur)
	if err != nil {
		b.t.Fatal(err)
	}
	counted := &scopeCounted{Pages: d.Pages}
	d.Pages = counted
	got, err := engine.DueEvents(ctx, engine.Open(d), cur)
	if err != nil {
		b.t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		b.t.Fatalf("scoped read: %+v\nfull read:   %+v", got, want)
	}
	if counted.lists != 0 {
		b.t.Fatalf("the scoped read listed everything %d times", counted.lists)
	}
	return got, counted
}

// cardsRead is the cards whose pages c listed.
func cardsRead(c *scopeCounted) []string {
	var out []string
	for _, p := range c.under {
		if rest, ok := strings.CutPrefix(p, "cards/"); ok {
			out = append(out, strings.TrimSuffix(rest, "/"))
		}
	}
	return out
}

// markAll is a cursor that has delivered everything on the board.
func (b *bench) markAll() notify.Cursor {
	b.t.Helper()
	due, _ := b.bothDue(b.deps, notify.Cursor{})
	var cur notify.Cursor
	for _, d := range due {
		cur.Mark(d.ID)
	}
	return cur
}

func (b *bench) writer() *eventlog.Log {
	return &eventlog.Log{Pages: b.files, IDs: b.deps.IDs, Clock: b.deps.Clock, Actor: b.deps.Actor, Engine: engine.Version, Flow: "f0"}
}

func (b *bench) append(l *eventlog.Log, e event.Event) event.Event {
	b.t.Helper()
	if err := l.Append(ctx, e); err != nil {
		b.t.Fatal(err)
	}
	return e
}

// claim writes a claimed event of c at the claim page of slot.
func (b *bench) claim(c state.Card, slot string) event.Event {
	b.t.Helper()
	l := b.writer()
	run := l.IDs.New("")
	e := l.NewEvent(c.ID, c.ID, event.Claimed, c.Step, &run, event.ClaimedData{Slot: slot, Agent: "work"}, nil)
	if ok, err := l.Claim(ctx, e); err != nil || !ok {
		b.t.Fatalf("claim %s: %v, %v", slot, ok, err)
	}
	return e
}

func wantDue(t *testing.T, due []engine.DueEvent, about string, ids ...string) {
	t.Helper()
	var got []string
	for _, d := range due {
		got = append(got, d.ID)
		if d.About != about {
			t.Errorf("event %s is about %q, want %q", d.ID, d.About, about)
		}
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("due = %v, want %v", got, ids)
	}
}

func wantRead(t *testing.T, c *scopeCounted, cards ...string) {
	t.Helper()
	if got := cardsRead(c); !slices.Equal(got, cards) {
		t.Errorf("cards read = %v, want %v", got, cards)
	}
}

func TestDueScopedNewEventOnOpenCard(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.untaken()
	c := b.untaken()
	b.untaken()
	cur := b.markAll()
	e := b.append(b.writer(), b.writer().NewEvent(c.ID, c.ID, event.Assigned, c.Step, nil, event.AssignedData{To: "github:bob"}, nil))
	due, read := b.bothDue(b.deps, cur)
	wantDue(t, due, "owner", e.ID)
	wantRead(t, read, c.ID)
}

func TestDueScopedCardDoneOnClosedCard(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.untaken()
	c := b.untaken()
	cur := b.markAll()
	l := b.writer()
	done := b.append(l, l.NewEvent(c.ID, c.ID, event.CardDone, c.Step, nil, event.CardDoneData{}, nil))
	due, read := b.bothDue(b.deps, cur)
	wantDue(t, due, "owner", done.ID)
	wantRead(t, read, c.ID)
	if due[0].Card.Status != state.Done {
		t.Fatalf("the card is %s, want done", due[0].Card.Status)
	}
}

func TestDueScopedLateEvent(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	inside, below := b.untaken(), b.untaken()
	cur := b.markAll()
	at := func(ago time.Duration, c state.Card) event.Event {
		clock := idstest.NewFakeClock(time.Now().Add(-ago))
		l := b.writer()
		l.IDs, l.Clock = ids.NewGen(clock, rand.Reader), clock
		return b.append(l, l.NewEvent(c.ID, "", event.Assigned, c.Step, nil, event.AssignedData{To: "github:bob"}, nil))
	}
	late := at(time.Hour, inside)
	at(2*notify.Window, below)
	if late.ID >= cur.HighWater {
		t.Fatalf("%s should sort below the high-water id %s", late.ID, cur.HighWater)
	}
	due, read := b.bothDue(b.deps, cur)
	// It sorts before its card_created, so the fold it has nobody's card to be about.
	wantDue(t, due, "", late.ID)
	wantRead(t, read, inside.ID)
}

func TestDueScopedClaim(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	c := b.untaken()
	b.untaken()
	cur := b.markAll()
	claim := b.claim(c, c.ID+"-1")
	due, read := b.bothDue(b.deps, cur)
	wantDue(t, due, "owner", claim.ID)
	wantRead(t, read, c.ID)

	delivered := cur
	delivered.Delivered = slices.Clone(cur.Delivered)
	delivered.Mark(claim.ID)
	due, read = b.bothDue(b.deps, delivered)
	wantDue(t, due, "")
	wantRead(t, read)

	file := filepath.Join(b.root, ".berimbau", "runs", "notify", "claims.json")
	for name, spoil := range map[string]func(){
		"deleted": func() {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		},
		"corrupt": func() { write(t, file, "{not json") },
		"null":    func() { write(t, file, "null") },
	} {
		t.Log(name)
		spoil()
		due, _ = b.bothDue(b.deps, cur)
		wantDue(t, due, "owner", claim.ID)
		rewritten := notify.ReadClaims(filepath.Dir(file))
		if got := rewritten[page.ClaimPath(c.ID, c.ID+"-1")]; got != claim.ID {
			t.Errorf("%s: claims.json holds %q, want %s", name, got, claim.ID)
		}
	}
}

func TestDueScopedBoardEvent(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.untaken()
	cur := b.markAll()
	l := b.writer()
	e := b.append(l, l.NewEvent("", "", event.FlowVersionSet, "", nil,
		event.FlowVersionSetData{Tree: strings.Repeat("a", 40), Commit: strings.Repeat("c", 40)}, nil))
	due, read := b.bothDue(b.deps, cur)
	wantDue(t, due, "board", e.ID)
	wantRead(t, read)
}

func TestDueScopedDeletedPage(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	withEvent, withClaim := b.untaken(), b.untaken()
	cur := b.markAll()
	l := b.writer()
	e := b.append(l, l.NewEvent(withEvent.ID, withEvent.ID, event.Assigned, withEvent.Step, nil, event.AssignedData{To: "github:bob"}, nil))
	claim := b.claim(withClaim, withClaim.ID+"-1")

	d := b.deps
	d.Pages = store.Cached(b.files, t.TempDir())
	full := d
	full.Pages = struct{ store.Pages }{d.Pages}
	if _, err := engine.DueEvents(ctx, engine.Open(full), cur); err != nil { // caches both pages
		t.Fatal(err)
	}
	inner := &filestoretest.Store{Store: b.files}
	for _, p := range []string{page.EventPath(withEvent.ID, e.ID), page.ClaimPath(withClaim.ID, withClaim.ID+"-1")} {
		if err := inner.Delete(p); err != nil {
			t.Fatal(err)
		}
	}
	due, _ := b.bothDue(d, cur)
	wantDue(t, due, "owner", e.ID, claim.ID)
}

func TestDueScopedEmptyDirectory(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	c := b.untaken()
	cur := b.markAll()
	empty := b.deps.IDs.New("")
	for _, p := range []string{"cards/" + empty, page.EventPath(c.ID, b.deps.IDs.New("")), page.ClaimPath(c.ID, c.ID+"-1"),
		page.EventPath(empty, b.deps.IDs.New(""))} {
		dir, err := b.files.PageDir(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	due, _ := b.bothDue(b.deps, cur)
	wantDue(t, due, "")
}

func TestDueScopedUndecodablePage(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	withEvent, withClaim := b.untaken(), b.untaken()
	cur := b.markAll()
	claimPath := page.ClaimPath(withClaim.ID, withClaim.ID+"-1")
	for _, p := range []string{page.EventPath(withEvent.ID, b.deps.IDs.New("")), claimPath} {
		if err := b.files.Create(ctx, store.NewPage{Path: p, Body: "junk"}); err != nil {
			t.Fatal(err)
		}
	}
	due, _ := b.bothDue(b.deps, cur)
	wantDue(t, due, "")
	claims := notify.ReadClaims(filepath.Join(b.root, ".berimbau", "runs", "notify"))
	if _, ok := claims[claimPath]; ok {
		t.Errorf("a skipped claim page was remembered: %v", claims)
	}
	// Not remembered, so its card is read again; an event's name keeps it due too.
	_, read := b.bothDue(b.deps, cur)
	wantRead(t, read, withEvent.ID, withClaim.ID)
}

func TestDueScopedEmptyBoard(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	d := b.deps
	d.Pages = &filestore.Store{Root: t.TempDir()} // not even the board's first event
	due, read := b.bothDue(d, notify.Cursor{})
	wantDue(t, due, "")
	wantRead(t, read)
}

// TestDueScopedFirstPass: the first pass delivers nothing, and the cursor it writes, like
// the next one's, is byte for byte what the full read writes.
func TestDueScopedFirstPass(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	n := b.notifier("desk")
	n.Self, n.About = true, "all"
	b.deps.Config.Notifiers = []config.Notifier{n}
	c := b.untaken()
	b.claim(c, c.ID+"-1")
	b.untaken()
	full := b.deps
	full.Pages = struct{ store.Pages }{b.files}
	file := filepath.Join(b.root, ".berimbau", "runs", "notify", "cursor.json")
	cursor := func(d engine.Deps) string {
		b.pass(d)
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first := cursor(b.deps)
	if got := b.got("desk"); len(got) != 0 {
		t.Fatalf("the first pass delivered %v", kindsOf(got))
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if want := cursor(full); first != want {
		t.Fatalf("first pass cursor %s, the full read's %s", first, want)
	}
	b.claim(c, c.ID+"-2")
	b.untaken()
	scoped := cursor(b.deps)
	write(t, file, first)
	if want := cursor(full); scoped != want {
		t.Fatalf("second pass cursor %s, the full read's %s", scoped, want)
	}
}

// TestDueWithoutScoper: a store that cannot list part of itself is read with one List.
func TestDueWithoutScoper(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	n := b.notifier("desk", event.CardCreated)
	n.Self = true
	b.deps.Config.Notifiers = []config.Notifier{n}
	counted := &scopeCounted{Pages: b.files}
	d := b.deps
	d.Pages = struct{ store.Pages }{counted}
	b.pass(d)
	c := b.untaken()
	b.pass(d)
	b.pass(d)
	if got := b.got("desk"); len(got) != 1 || got[0].Event.ID != c.ID {
		t.Fatalf("desk got %+v, want the new card once", got)
	}
	if counted.lists != 3 || len(counted.under) != 0 || counted.namesCalled != 0 {
		t.Fatalf("lists %d, scoped lists %v, names %d; want one List a pass", counted.lists, counted.under, counted.namesCalled)
	}
}

package engine_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

// recorder records the pages created through it and can fail or interfere with one.
type recorder struct {
	store.Pages
	created []store.NewPage
	calls   int
	failOn  int                 // the call to Create that fails with ErrUnavailable
	before  func(store.NewPage) // runs ahead of each Create
}

func (r *recorder) Create(ctx context.Context, n store.NewPage) error {
	r.calls++
	if r.calls == r.failOn {
		return store.ErrUnavailable
	}
	if r.before != nil {
		r.before(n)
	}
	err := r.Pages.Create(ctx, n)
	if err == nil {
		r.created = append(r.created, n)
	}
	return err
}

// copyProject is a project whose store is read through the cache, as the CLI's is.
func copyProject(t *testing.T) *project {
	t.Helper()
	p := newProject(t)
	p.deps.Pages = store.Cached(p.pages, t.TempDir())
	return p
}

func destination(t *testing.T, author string) *filestore.Store {
	return &filestore.Store{Root: t.TempDir(), Author: author}
}

func (p *project) writer(actor event.Actor) *eventlog.Log {
	return &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0", Actor: actor}
}

func (p *project) byEngine() *eventlog.Log {
	a := engine.ActorOf(p.engine())
	a.Kind, a.ID = event.ActorEngine, "engine"
	return p.writer(a)
}

func (p *project) add(t *testing.T, title, body string) state.Card {
	t.Helper()
	c, err := p.engine().New(ctx, title, body)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func appendEvent(t *testing.T, l *eventlog.Log, ev event.Event) {
	t.Helper()
	if err := l.Append(ctx, ev); err != nil {
		t.Fatal(err)
	}
}

func (p *project) finish(t *testing.T, c state.Card) {
	t.Helper()
	l := p.byEngine()
	appendEvent(t, l, l.NewEvent(c.ID, c.Head, event.CardDone, c.Step, nil, event.CardDoneData{}, nil))
}

func (p *project) claim(t *testing.T, c state.Card) {
	t.Helper()
	l := p.byEngine()
	run := ids.New().New(c.Head)
	if _, err := l.Claim(ctx, l.NewEvent(c.ID, c.Head, event.Claimed, c.Step, &run,
		event.ClaimedData{Slot: c.NextSlot(), Agent: "planner", Attempt: 1}, nil)); err != nil {
		t.Fatal(err)
	}
}

// board fills a source with a done card, an idle card, a claim and a board event.
func (p *project) fill(t *testing.T) {
	t.Helper()
	done := p.add(t, "done card", "its body")
	p.claim(t, done)
	l := p.byEngine()
	v, err := p.engine().Card(ctx, done.ID)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := p.engine().Stop(ctx, done.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	appendEvent(t, l, l.NewEvent(done.ID, stopped.Head, event.RunEnded, done.Step, &v.Card.Active.ID,
		event.RunEndedData{Outcome: "failed", Agent: "planner", Attempt: 1}, nil))
	after, err := p.engine().Card(ctx, done.ID)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := p.engine().Move(ctx, done.ID, after.Card.Step, "again")
	if err != nil {
		t.Fatal(err)
	}
	p.finish(t, moved)
	p.add(t, "idle card", "")
	me := p.writer(engine.ActorOf(p.engine()))
	appendEvent(t, me, me.NewEvent("", "", event.FlowVersionSet, "", nil,
		event.FlowVersionSetData{Tree: strings.Repeat("a", 40), Commit: strings.Repeat("c", 40)}, nil))
}

// dump is every page of s by path, as "body".
func dump(t *testing.T, s store.Pages) map[string]string {
	t.Helper()
	rows, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		v, err := s.Latest(ctx, r.Path)
		if err != nil {
			t.Fatal(err)
		}
		out[r.Path] = v.Body
	}
	return out
}

func cardsOf(t *testing.T, s store.Pages) []state.Card {
	t.Helper()
	snap, err := (&eventlog.Log{Pages: s}).Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []state.Card
	for _, h := range snap.Cards {
		out = append(out, state.Fold(h))
	}
	return out
}

func copyOK(t *testing.T, p *project, dest store.Pages) engine.CopyReport {
	t.Helper()
	r, err := p.engine().CopyStore(ctx, dest, "github:ana")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// copyRefused copies and wants an error naming every one of want and no page written.
func copyRefused(t *testing.T, p *project, dest store.Pages, want ...string) {
	t.Helper()
	r := &recorder{Pages: dest}
	_, err := p.engine().CopyStore(ctx, r, "github:ana")
	if err == nil {
		t.Fatal("the copy was not refused")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error = %v, want one mentioning %q", err, w)
		}
	}
	if r.calls != 0 {
		t.Errorf("a refused copy called Create %d times", r.calls)
	}
}

func TestCopyStoreCopiesEveryPage(t *testing.T) {
	p := copyProject(t)
	p.fill(t)
	dest := destination(t, "github:ana")
	r := &recorder{Pages: dest}
	got := copyOK(t, p, r)

	source := dump(t, p.pages)
	if n := len(source); got != (engine.CopyReport{Copied: n}) {
		t.Errorf("report = %+v, want %d copied", got, n)
	}
	if !reflect.DeepEqual(dump(t, dest), source) {
		t.Errorf("destination differs from the source:\n%v\n%v", dump(t, dest), source)
	}
	cards := cardsOf(t, p.pages)
	if len(cards) != 2 || cards[0].Status != state.Done || cards[1].Status != state.Idle {
		t.Fatalf("source cards = %+v", cards)
	}
	if !reflect.DeepEqual(cardsOf(t, dest), cards) {
		t.Errorf("cards differ: %+v\nwant %+v", cardsOf(t, dest), cards)
	}
	claims, boards, people := 0, 0, false
	for _, n := range r.created {
		_, claim, _, _ := page.ParsePath(n.Path)
		if claim {
			claims++
		}
		if strings.HasPrefix(n.Path, "board/") {
			boards++
		}
		ev, err := page.Decode(n.Path, n.Body)
		if err != nil {
			t.Fatal(err)
		}
		human := ev.Actor.Kind == event.ActorHuman
		if people && !human {
			t.Errorf("%s is written after a person's page", n.Path)
		}
		people = people || human
		want, err := page.Encode(ev)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(n.Tags, want.Tags) || n.Abstract != want.Abstract || n.Kind != want.Kind || n.Tier != want.Tier || n.Pinned != want.Pinned {
			t.Errorf("%s written as %+v, want %+v", n.Path, n, want)
		}
	}
	if claims != 1 || boards != 1 {
		t.Errorf("copied %d claims and %d board events, want 1 and 1", claims, boards)
	}
}

func TestCopyStoreTwiceWritesNothing(t *testing.T) {
	p := copyProject(t)
	p.fill(t)
	dest := destination(t, "github:ana")
	first := copyOK(t, p, dest)
	r := &recorder{Pages: dest}
	if got := copyOK(t, p, r); got != (engine.CopyReport{Already: first.Copied}) || r.calls != 0 {
		t.Errorf("second run = %+v with %d creates, want %d already and none", got, r.calls, first.Copied)
	}
}

func TestCopyStoreResumesAfterFailure(t *testing.T) {
	p := copyProject(t)
	p.fill(t)
	dest := destination(t, "github:ana")
	if _, err := p.engine().CopyStore(ctx, &recorder{Pages: dest, failOn: 3}, "github:ana"); !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
	source := dump(t, p.pages)
	if got := copyOK(t, p, dest); got != (engine.CopyReport{Copied: len(source) - 2, Already: 2}) {
		t.Errorf("rerun = %+v of %d pages", got, len(source))
	}
	if !reflect.DeepEqual(dump(t, dest), source) {
		t.Error("destination differs from the source")
	}
}

func TestCopyStoreEmptySource(t *testing.T) {
	p := copyProject(t)
	if got := copyOK(t, p, destination(t, "github:ana")); got != (engine.CopyReport{}) {
		t.Errorf("report = %+v, want zeros", got)
	}
}

// lastPath is the path that sorts last among s's pages.
func lastPath(t *testing.T, s store.Pages) string {
	t.Helper()
	rows, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return rows[len(rows)-1].Path
}

func TestCopyStoreDifferentBodyStops(t *testing.T) {
	p := copyProject(t)
	p.fill(t)
	dest := destination(t, "github:ana")
	path := lastPath(t, p.pages)
	if err := dest.Create(ctx, store.NewPage{Path: path, Body: "# something else\n"}); err != nil {
		t.Fatal(err)
	}
	copyRefused(t, p, dest, path)
}

func TestCopyStoreExistsRace(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same=%v", same), func(t *testing.T) {
			p := copyProject(t)
			p.add(t, "a card", "")
			dest := destination(t, "github:ana")
			r := &recorder{Pages: dest, before: func(n store.NewPage) {
				if _, _, _, ok := page.ParsePath(n.Path); !ok {
					return // the key check
				}
				if !same {
					n.Body = "# another\n"
				}
				if err := dest.Create(ctx, n); err != nil {
					t.Fatal(err)
				}
			}}
			got, err := p.engine().CopyStore(ctx, r, "github:ana")
			if same && (err != nil || got != (engine.CopyReport{Already: 1})) {
				t.Errorf("CopyStore = %+v, %v; want 1 already", got, err)
			}
			if !same && (err == nil || !strings.Contains(err.Error(), lastPath(t, p.pages))) {
				t.Errorf("error = %v, want one naming the page", err)
			}
		})
	}
}

func TestCopyStoreScrubbedBodyIsSame(t *testing.T) {
	p := copyProject(t)
	p.add(t, "a card", "the key is AKIAIOSFODNN7EXAMPLE")
	body := dump(t, p.pages)[lastPath(t, p.pages)]
	if page.Scrub(body) == body {
		t.Fatal("the sanitizer leaves this body as it is: the test needs one it rewrites")
	}
	dest := destination(t, "github:ana")
	dest.Scrub = page.Scrub
	copyOK(t, p, dest)
	if got := copyOK(t, p, dest); got != (engine.CopyReport{Already: 1}) {
		t.Errorf("rerun = %+v", got)
	}
}

func TestCopyStoreRefusesAnotherPersonsEvent(t *testing.T) {
	p := copyProject(t)
	bob := p.writer(event.Actor{Kind: event.ActorHuman, ID: "github:bob", Machine: "desktop"})
	var want []string
	for _, title := range []string{"one", "two"} {
		ev := bob.NewEvent("", "", event.CardCreated, "plan", nil,
			event.CardCreatedData{Step: "plan"}, map[string]string{"title": title})
		appendEvent(t, bob, ev)
		want = append(want, "event "+ev.ID+", card "+ev.Card+", card_created by github:bob")
	}
	copyRefused(t, p, destination(t, "github:ana"), want...)

	mine := copyProject(t)
	mine.add(t, "a card", "")
	if _, err := mine.engine().CopyStore(ctx, destination(t, "github:ana"), "Ana"); err != nil {
		t.Errorf("Ana is github:ana: %v", err)
	}
}

func TestCopyStoreRefusesRunningCard(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped=%v", stop), func(t *testing.T) {
			p := copyProject(t)
			c := p.add(t, "a card", "")
			p.claim(t, c)
			if stop {
				stopped, err := p.engine().Stop(ctx, c.ID, "")
				if err != nil || stopped.Status != state.Stopped || len(stopped.Open) != 1 {
					t.Fatalf("Stop = %+v, %v; want a stopped card with an open run", stopped, err)
				}
			}
			copyRefused(t, p, destination(t, "github:ana"), c.ID, "berimbau tick", "berimbau stop")
		})
	}
}

func TestCopyStoreRefusesTamperedPage(t *testing.T) {
	p := copyProject(t)
	c := p.add(t, "a card", "")
	if _, err := p.engine().Status(ctx); err != nil { // the cache sees the first version
		t.Fatal(err)
	}
	files := p.pages.(*filestore.Store)
	path := lastPath(t, files)
	v, err := files.Latest(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := files.PageDir(path)
	if err != nil {
		t.Fatal(err)
	}
	v.Supersedes, v.ID = v.ID, "forged"
	v.Body = strings.Replace(v.Body, "a card", "forged", 1)
	v.UpdatedAt = v.UpdatedAt.Add(1e9)
	if err := files.Link(dir, 2, v); err != nil {
		t.Fatal(err)
	}
	copyRefused(t, p, destination(t, "github:ana"), c.ID, path, "tampered")
}

func TestCopyStoreWrongAuthor(t *testing.T) {
	p := copyProject(t)
	p.fill(t)
	dest := destination(t, "github:bob")
	if _, err := p.engine().CopyStore(ctx, dest, "github:ana"); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("error = %v, want one saying the key is another user's", err)
	}
	written := dump(t, dest)
	if len(written) != 1 {
		t.Fatalf("wrote %d pages, want 1", len(written))
	}
	for path, body := range written {
		ev, err := page.Decode(path, body)
		if err != nil || ev.Actor.Kind == event.ActorHuman {
			t.Errorf("the page written is %s by %s, %v; want one that is not a person's", ev.Kind, ev.Actor.Kind, err)
		}
	}

	// A person's page already there under another author.
	q := copyProject(t)
	q.add(t, "a card", "")
	path := lastPath(t, q.pages)
	other := destination(t, "github:bob")
	if err := other.Create(ctx, store.NewPage{Path: path, Body: dump(t, q.pages)[path]}); err != nil {
		t.Fatal(err)
	}
	copyRefused(t, q, other, path, "github:bob")
}

// TestCopyStoreWrongKeyWritesNoPersonsPage: however many times it runs with another user's
// key, no person's page is written under that user, so the right key finishes the copy. It
// covers a source of only a person's events, and one whose other pages fill up run by run.
func TestCopyStoreWrongKeyWritesNoPersonsPage(t *testing.T) {
	for name, fill := range map[string]func(*testing.T, *project){
		"only people": func(t *testing.T, p *project) { p.add(t, "one", ""); p.add(t, "two", "") },
		"mixed":       func(t *testing.T, p *project) { p.fill(t) },
	} {
		t.Run(name, func(t *testing.T) {
			p := copyProject(t)
			fill(t, p)
			source := dump(t, p.pages)
			dest := destination(t, "github:bob")
			for run := range len(source) + 1 {
				before := len(dump(t, dest))
				if _, err := p.engine().CopyStore(ctx, dest, "github:ana"); err == nil || !strings.Contains(err.Error(), "another user") {
					t.Fatalf("run %d: error = %v, want one saying the key is another user's", run, err)
				}
				written := dump(t, dest)
				if len(written) != before+1 {
					t.Fatalf("run %d wrote %d pages, want 1", run, len(written)-before)
				}
				for path, body := range written {
					if _, _, _, ok := page.ParsePath(path); !ok {
						continue
					}
					if ev, err := page.Decode(path, body); err != nil || ev.Actor.Kind == event.ActorHuman {
						t.Fatalf("run %d wrote %s, %s by %s, %v: a person's page under another user", run, path, ev.Kind, ev.Actor.Kind, err)
					}
				}
			}
			dest.Author = "github:ana"
			got := copyOK(t, p, dest)
			if got.Copied+got.Already != len(source) {
				t.Errorf("the right key: %+v of %d pages", got, len(source))
			}
			after := dump(t, dest)
			for path, body := range source {
				if after[path] != body {
					t.Errorf("%s differs from the source", path)
				}
			}
		})
	}
}

func TestCopyStoreIgnoresOtherPages(t *testing.T) {
	p := copyProject(t)
	p.add(t, "a card", "")
	if err := p.pages.Create(ctx, store.NewPage{Path: "notes/x.md", Body: "# a note\n"}); err != nil {
		t.Fatal(err)
	}
	dest := destination(t, "github:ana")
	if got := copyOK(t, p, dest); got != (engine.CopyReport{Copied: 1, Ignored: 1}) {
		t.Errorf("report = %+v", got)
	}
	if _, err := dest.Latest(ctx, "notes/x.md"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the note was copied: %v", err)
	}
}

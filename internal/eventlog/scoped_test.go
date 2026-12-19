package eventlog_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore/filestoretest"
)

// unscoped hides the Scoper of the Pages it wraps.
type unscoped struct{ store.Pages }

// TestLoadCardScopedMatchesFullList: the scoped read and the full List show the same
// card and board after each kind of change made behind a first read.
func TestLoadCardScopedMatchesFullList(t *testing.T) {
	cases := []struct {
		name string
		do   func(t *testing.T, alice, bob *filestoretest.Store, l *eventlog.Log, c event.Event)
	}{
		{"event from another process", func(t *testing.T, _, bob *filestoretest.Store, _ *eventlog.Log, c event.Event) {
			b := newLog(bob, engine)
			must(t, b.Append(ctx, b.NewEvent(c.ID, c.ID, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)))
		}},
		{"overwritten page", func(t *testing.T, _, bob *filestoretest.Store, _ *eventlog.Log, c event.Event) {
			forged := c
			forged.Text = map[string]string{"title": "forged"}
			must(t, bob.Overwrite(page.EventPath(c.ID, c.ID), encode(t, forged).Body))
		}},
		{"deleted page", func(t *testing.T, alice, _ *filestoretest.Store, _ *eventlog.Log, c event.Event) {
			must(t, alice.Delete(page.EventPath(c.ID, c.ID)))
		}},
		{"undecodable page", func(t *testing.T, alice, _ *filestoretest.Store, l *eventlog.Log, c event.Event) {
			must(t, alice.Create(ctx, store.NewPage{Path: page.EventPath(c.ID, l.IDs.New(c.ID)), Body: "junk"}))
		}},
		{"event after card_done", func(t *testing.T, _, _ *filestoretest.Store, l *eventlog.Log, c event.Event) {
			done := l.NewEvent(c.ID, c.ID, event.CardDone, "plan", nil, event.CardDoneData{}, nil)
			must(t, l.Append(ctx, done))
			must(t, l.Append(ctx, l.NewEvent(c.ID, done.ID, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			alice, bob := people(t)
			pages := store.Cached(alice, t.TempDir())
			scoped, full := newLog(pages, engine), newLog(unscoped{pages}, engine)
			scoped.Memo, full.Memo = &eventlog.Memo{}, &eventlog.Memo{}
			c := newCard(t, scoped)
			must(t, scoped.Append(ctx, flowSet(scoped, "", strings.Repeat("a", 40), "")))
			for _, l := range []*eventlog.Log{scoped, full} {
				if _, _, _, err := l.LoadCard(ctx, c.ID); err != nil {
					t.Fatal(err)
				}
			}
			tc.do(t, alice, bob, scoped, c)
			wantID, wantCard, wantBoard, err := full.LoadCard(ctx, c.ID)
			must(t, err)
			id, card, board, err := scoped.LoadCard(ctx, c.ID)
			must(t, err)
			if id != wantID || !reflect.DeepEqual(card, wantCard) || !reflect.DeepEqual(board, wantBoard) {
				t.Errorf("scoped = %q %+v %+v\nfull   = %q %+v %+v", id, card, board, wantID, wantCard, wantBoard)
			}
			loaded, err := scoped.Load(ctx, c.ID)
			must(t, err)
			if want, err := full.Load(ctx, c.ID); err != nil || !reflect.DeepEqual(loaded, want) {
				t.Errorf("Load scoped = %+v\nfull = %+v (%v)", loaded, want, err)
			}
		})
	}
}

func TestLoadCardRefErrors(t *testing.T) {
	alice, _ := people(t)
	scoped := newLog(alice, engine)
	a := newCard(t, scoped)
	b := newCard(t, scoped)
	common := 0
	for common < len(a.ID) && a.ID[common] == b.ID[common] {
		common++
	}
	first, second := a.ID, b.ID
	if first > second {
		first, second = second, first
	}
	refs := []struct{ ref, want string }{
		{"zzzz", `no card "zzzz"`},
		{a.ID[:common], `card "` + a.ID[:common] + `" is ambiguous: ` + first + ", " + second},
		{"", "no card given"},
		{" \t ", "no card given"},
	}
	for name, l := range map[string]*eventlog.Log{"scoped": scoped, "unscoped": newLog(unscoped{alice}, engine)} {
		for _, r := range refs {
			if _, _, _, err := l.LoadCard(ctx, r.ref); err == nil || err.Error() != r.want {
				t.Errorf("%s LoadCard(%q) err = %v, want %s", name, r.ref, err, r.want)
			}
			if _, err := l.Resolve(ctx, r.ref); err == nil || err.Error() != r.want {
				t.Errorf("%s Resolve(%q) err = %v, want %s", name, r.ref, err, r.want)
			}
		}
		for _, ref := range []string{a.ID, strings.ToUpper("  " + a.ID[:common+1] + " ")} {
			if ref == "" || !strings.HasPrefix(a.ID, strings.ToLower(strings.TrimSpace(ref))) {
				continue
			}
			if id, _, _, err := l.LoadCard(ctx, ref); err != nil || id != a.ID {
				t.Errorf("%s LoadCard(%q) = %q, %v, want %s", name, ref, id, err, a.ID)
			}
		}
	}
}

// TestLoadCardEmptyDirIsNoCard: a card directory that holds no page is no card, as in
// the full List.
func TestLoadCardEmptyDirIsNoCard(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	c := newCard(t, l)
	pageDir, err := alice.PageDir("cards/ffffffffffffffffffffffffff")
	must(t, err)
	must(t, os.MkdirAll(pageDir, 0o755))
	if _, _, _, err := l.LoadCard(ctx, "ffff"); err == nil || err.Error() != `no card "ffff"` {
		t.Fatalf("err = %v", err)
	}
	if id, _, _, err := l.LoadCard(ctx, c.ID); err != nil || id != c.ID {
		t.Fatalf("id = %q, err = %v", id, err)
	}
}

// TestResolveEmptyDirAgreesWithFullList: Resolve and LoadCard give, scoped and unscoped,
// the same answer when a card directory holds no page: alone it is no card, and sharing a
// prefix with a real card it does not make the prefix ambiguous.
func TestResolveEmptyDirAgreesWithFullList(t *testing.T) {
	alice, _ := people(t)
	scoped := newLog(alice, engine)
	full := newLog(unscoped{alice}, engine)
	c := newCard(t, scoped)
	mk := func(id string) {
		dir, err := alice.PageDir("cards/" + id)
		must(t, err)
		must(t, os.MkdirAll(dir, 0o755))
	}
	alone := "ffffffffffffffffffffffffff"
	mk(alone)
	sibling := c.ID[:len(c.ID)-1] + "~"
	mk(sibling)
	for name, l := range map[string]*eventlog.Log{"scoped": scoped, "unscoped": full} {
		if _, err := l.Resolve(ctx, "ffff"); err == nil || err.Error() != `no card "ffff"` {
			t.Errorf("%s Resolve(ffff) err = %v", name, err)
		}
		if _, _, _, err := l.LoadCard(ctx, "ffff"); err == nil || err.Error() != `no card "ffff"` {
			t.Errorf("%s LoadCard(ffff) err = %v", name, err)
		}
		short := c.ID[:len(c.ID)-2]
		if id, err := l.Resolve(ctx, short); err != nil || id != c.ID {
			t.Errorf("%s Resolve(%s) = %q, %v", name, short, id, err)
		}
		if id, _, _, err := l.LoadCard(ctx, short); err != nil || id != c.ID {
			t.Errorf("%s LoadCard(%s) = %q, %v", name, short, id, err)
		}
	}
}

// TestScopedReadIsNotAFullList: a Memo filled by a scoped read is not taken for a full
// List by a later Snapshot.
func TestScopedReadIsNotAFullList(t *testing.T) {
	alice, bob := people(t)
	l := newLog(alice, engine)
	l.Memo = &eventlog.Memo{}
	counted := &scopedCounter{Pages: alice}
	l.Pages = counted
	a := newCard(t, l)
	if _, err := l.Load(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	b := newLog(bob, engine)
	other := newCard(t, b)
	if counted.lists != 0 {
		t.Fatalf("scoped read listed %d times", counted.lists)
	}
	snap, err := l.Snapshot(ctx)
	must(t, err)
	if counted.lists != 1 || len(snap.Cards) != 2 || snap.Cards[0].Card > snap.Cards[1].Card {
		t.Fatalf("lists = %d, cards = %d", counted.lists, len(snap.Cards))
	}
	seen := map[string]bool{}
	for _, h := range snap.Cards {
		seen[h.Card] = true
	}
	if !seen[a.ID] || !seen[other.ID] {
		t.Errorf("Snapshot cards = %v, want both %s and %s", seen, a.ID, other.ID)
	}
}

type scopedCounter struct {
	store.Pages
	lists int
}

func (c *scopedCounter) List(ctx context.Context) ([]store.Summary, error) {
	c.lists++
	return c.Pages.List(ctx)
}

func (c *scopedCounter) ListUnder(ctx context.Context, prefix string) ([]store.Summary, error) {
	sc, _ := store.ScopeOf(c.Pages)
	return sc.ListUnder(ctx, prefix)
}

func (c *scopedCounter) Names(ctx context.Context, prefix string) ([]string, error) {
	sc, _ := store.ScopeOf(c.Pages)
	return sc.Names(ctx, prefix)
}

func TestScopedReadLoadBoard(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	newCard(t, l)
	set := flowSet(l, "", strings.Repeat("a", 40), "")
	must(t, l.Append(ctx, set))
	h, err := l.LoadBoard(ctx)
	must(t, err)
	want, err := newLog(unscoped{alice}, engine).LoadBoard(ctx)
	must(t, err)
	if len(h.Records) != 1 || h.Records[0].ID != set.ID || !reflect.DeepEqual(h, want) {
		t.Fatalf("board = %+v, want %+v", h, want)
	}
}

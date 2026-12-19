package eventlog_test

import (
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/page"
	"berimbau/internal/store"
)

// TestLoadCardMatchesParts: LoadCard is Resolve + Load + LoadBoard from one List, with a
// tampered, an overwritten-then-deleted and a skipped page in the store.
func TestLoadCardMatchesParts(t *testing.T) {
	alice, bob := people(t)
	l := newLog(store.Cached(alice, t.TempDir()), engine)
	counted := &listCounter{Pages: l.Pages}
	l.Pages = counted

	if _, _, _, err := l.LoadCard(ctx, "abc"); err == nil || err.Error() != `no card "abc"` {
		t.Fatalf("empty store: err = %v, want no card", err)
	}

	one, two, three := newCard(t, l), newCard(t, l), newCard(t, l)
	must(t, l.Append(ctx, flowSet(l, "", strings.Repeat("a", 40), "")))
	// a skipped page
	must(t, alice.Create(ctx, store.NewPage{Path: page.EventPath(one.ID, l.IDs.New(one.ID)), Body: "junk"}))
	// a tampered page
	forged := two
	forged.Text = map[string]string{"title": "forged"}
	must(t, bob.Overwrite(page.EventPath(two.ID, two.ID), encode(t, forged).Body))
	// an overwritten page, cached, then deleted
	gone := page.EventPath(three.ID, three.ID)
	must(t, alice.Overwrite(gone, "# forged\n"))
	if _, err := l.LoadAll(ctx); err != nil {
		t.Fatal(err)
	}
	must(t, alice.Delete(gone))

	for _, c := range []event.Event{one, two, three} {
		wantID, err := l.Resolve(ctx, c.ID[:12])
		must(t, err)
		wantCard, err := l.Load(ctx, wantID)
		must(t, err)
		wantBoard, err := l.LoadBoard(ctx)
		must(t, err)
		counted.lists = 0
		id, card, board, err := l.LoadCard(ctx, strings.ToUpper(" "+c.ID[:12]))
		must(t, err)
		if counted.lists != 1 {
			t.Errorf("LoadCard listed %d times, want 1", counted.lists)
		}
		if id != wantID || !reflect.DeepEqual(card, wantCard) || !reflect.DeepEqual(board, wantBoard) {
			t.Errorf("LoadCard(%s) = %q %+v %+v\nwant %q %+v %+v", c.ID, id, card, board, wantID, wantCard, wantBoard)
		}
	}
	_, c1, _, _ := l.LoadCard(ctx, one.ID)
	_, c2, _, _ := l.LoadCard(ctx, two.ID)
	_, c3, _, _ := l.LoadCard(ctx, three.ID)
	if len(c1.Skipped) != 1 || !c2.Records[0].Tampered || len(c3.Skipped) != 1 {
		t.Errorf("the pages under test are not in the result: %+v %+v %+v", c1, c2, c3)
	}

	counted.lists = 0
	if _, _, _, err := l.LoadCard(ctx, "  "); err == nil || err.Error() != "no card given" || counted.lists != 0 {
		t.Errorf("empty ref: err = %v, lists = %d", err, counted.lists)
	}
}

// TestResolveRowsDuplicatePrefix: several pages of one card count once; two cards that
// share the prefix are ambiguous, and their ids come in order.
func TestResolveRowsDuplicatePrefix(t *testing.T) {
	alice, _ := people(t)
	l := newLog(alice, engine)
	a := newCard(t, l)
	must(t, l.Append(ctx, l.NewEvent(a.ID, a.ID, event.Moved, "fix", nil, event.MovedData{From: "plan", To: "fix"}, nil)))
	if id, _, _, err := l.LoadCard(ctx, a.ID[:4]); err != nil || id != a.ID {
		t.Fatalf("one card with two pages: id = %q, err = %v", id, err)
	}
	b := newCard(t, l)
	common := 0
	for common < len(a.ID) && a.ID[common] == b.ID[common] {
		common++
	}
	_, _, _, err := l.LoadCard(ctx, a.ID[:common])
	want := `card "` + a.ID[:common] + `" is ambiguous: ` + a.ID + ", " + b.ID
	if a.ID > b.ID {
		want = `card "` + a.ID[:common] + `" is ambiguous: ` + b.ID + ", " + a.ID
	}
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

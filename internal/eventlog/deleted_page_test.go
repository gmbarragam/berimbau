package eventlog_test

import (
	"slices"
	"testing"

	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
)

// A page that was overwritten, cached, then deleted from the store is skipped with
// a warning naming it; the rest of the board reads normally.
func TestSnapshotSkipsOverwrittenPageDeletedFromStore(t *testing.T) {
	alice, bob := people(t)
	al := newLog(alice, engine)
	c1 := newCard(t, al)
	c2 := newCard(t, al)

	path := page.EventPath(c1.ID, c1.ID)
	if err := alice.Overwrite(path, "# forged\n"); err != nil {
		t.Fatal(err)
	}

	bl := newLog(store.Cached(bob, t.TempDir()), engine)
	if _, err := bl.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := alice.Delete(path); err != nil {
		t.Fatal(err)
	}

	snap, err := bl.Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot stopped for the whole board (healthy card %s): %v", c2.ID, err)
	}
	if len(snap.Cards) != 2 {
		t.Fatalf("got %d cards, want 2", len(snap.Cards))
	}
	want := eventlog.Skip{Path: path, Why: eventlog.TamperedUnrecoverable}
	if !slices.ContainsFunc(snap.Cards, func(h eventlog.History) bool { return slices.Contains(h.Skipped, want) }) {
		t.Errorf("no card skips %+v", want)
	}
}

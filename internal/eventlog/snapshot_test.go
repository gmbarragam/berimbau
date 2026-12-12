package eventlog_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
)

type listCounter struct {
	store.Pages
	lists int
}

func (c *listCounter) List(ctx context.Context) ([]store.Summary, error) {
	c.lists++
	return c.Pages.List(ctx)
}

// TestSnapshotMatchesLoads: Snapshot is LoadAll plus LoadBoard, skips and tampered
// pages included, from one List.
func TestSnapshotMatchesLoads(t *testing.T) {
	alice, bob := people(t)
	l := newLog(alice, event.Actor{Kind: event.ActorHuman, ID: "github:alice", Machine: "laptop"})
	counted := &listCounter{Pages: l.Pages}
	l.Pages = counted

	empty, err := l.Snapshot(ctx)
	must(t, err)
	if len(empty.Cards) != 0 || !reflect.DeepEqual(empty.Board, eventlog.History{}) {
		t.Errorf("empty store: %+v", empty)
	}

	one, two := newCard(t, l), newCard(t, l)
	set := flowSet(l, "", strings.Repeat("a", 40), "")
	must(t, l.Append(ctx, set))
	must(t, alice.Create(ctx, store.NewPage{Path: "board/notes.md", Body: "# notes\n"}))
	must(t, alice.Create(ctx, store.NewPage{Path: page.EventPath(one.ID, l.IDs.New(one.ID)), Body: "junk"}))
	forged := two
	forged.Text = map[string]string{"title": "forged"}
	must(t, bob.Overwrite(page.EventPath(two.ID, two.ID), encode(t, forged).Body))

	all, err := l.LoadAll(ctx)
	must(t, err)
	board, err := l.LoadBoard(ctx)
	must(t, err)
	counted.lists = 0
	got, err := l.Snapshot(ctx)
	must(t, err)
	if counted.lists != 1 {
		t.Errorf("Snapshot listed %d times, want 1", counted.lists)
	}
	if !reflect.DeepEqual(got.Cards, all) || !reflect.DeepEqual(got.Board, board) {
		t.Errorf("Snapshot = %+v\nLoadAll = %+v\nLoadBoard = %+v", got, all, board)
	}
	if len(got.Cards) != 2 || len(got.Cards[0].Skipped) != 1 || !got.Cards[1].Records[0].Tampered || len(got.Board.Skipped) != 1 {
		t.Errorf("the pages under test are not in the snapshot: %+v", got)
	}
}

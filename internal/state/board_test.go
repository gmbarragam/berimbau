package state_test

import (
	"encoding/json"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

const (
	t1 = "1111111111111111111111111111111111111111"
	t2 = "2222222222222222222222222222222222222222222222222222222222222222"
	t3 = "3333333333333333333333333333333333333333"
)

// boardLog builds the board's history one flow_version_set at a time.
type boardLog struct {
	gen  *ids.Gen
	h    eventlog.History
	head string
}

func newBoardLog() *boardLog { return &boardLog{gen: idstest.NewSeeded(idstest.NewFakeClock(t0), 2)} }

func (b *boardLog) set(tree, prev string, actor event.Actor, author string) string {
	b.head = b.gen.New(b.head)
	raw, _ := json.Marshal(event.FlowVersionSetData{Tree: tree, Commit: t1, Prev: prev, MinEngine: "0.2.0"})
	b.h.Records = append(b.h.Records, eventlog.Record{Event: event.Event{ID: b.head, TS: stamp.Of(t0), Kind: event.FlowVersionSet,
		Actor: actor, Engine: "0.1.0", Flow: "f0", Data: raw}, Path: "board/events/" + b.head + ".md", Author: author})
	return b.head
}

func (b *boardLog) fold() state.BoardState { return state.FoldBoard(b.h) }

func active(t *testing.T, s state.BoardState, tree string, warnings int) {
	t.Helper()
	got := ""
	if s.Flow != nil {
		got = s.Flow.Tree
	}
	if got != tree || len(s.Warnings) != warnings {
		t.Errorf("active flow %q with warnings %q; want %q with %d warning(s)", got, s.Warnings, tree, warnings)
	}
}

func TestFoldBoardFirstSetNeedsNoPrev(t *testing.T) {
	b := newBoardLog()
	b.set(t1, t3, ana, "ana")
	active(t, b.fold(), "", 1)
	id := b.set(t1, "", ana, "ana")
	s := b.fold()
	active(t, s, t1, 1)
	want := state.FlowVersion{Event: id, Tree: t1, Commit: t1, MinEngine: "0.2.0", By: "github:ana", At: stamp.Of(t0)}
	if *s.Flow != want {
		t.Errorf("Flow = %+v, want %+v", *s.Flow, want)
	}
}

func TestFoldBoardStalePrevIsIgnored(t *testing.T) {
	b := newBoardLog()
	b.set(t1, "", ana, "ana")
	b.set(t2, t1, bob, "bob")
	active(t, b.fold(), t2, 0)
	b.set(t3, t1, ana, "ana")
	s := b.fold()
	active(t, s, t2, 1)
	if !strings.Contains(s.Warnings[0], "prev") {
		t.Errorf("warning %q does not name the stale prev", s.Warnings[0])
	}
}

// Two updates that both saw t1 active: the lower id applies, the other is ignored,
// whatever order the store lists them in.
func TestFoldBoardLowerIDWinsARace(t *testing.T) {
	b := newBoardLog()
	b.set(t1, "", ana, "ana")
	first := b.set(t2, t1, ana, "ana")
	b.set(t3, t1, bob, "bob")
	s := b.fold()
	active(t, s, t2, 1)
	if s.Flow.Event != first {
		t.Errorf("Flow.Event = %s, want the lower id %s", s.Flow.Event, first)
	}
}

func TestFoldBoardPeopleAndIDRules(t *testing.T) {
	for name, set := range map[string]func(b *boardLog){
		"engine actor":         func(b *boardLog) { b.set(t1, "", robot, "") },
		"actor is not author":  func(b *boardLog) { b.set(t1, "", ana, "bob") },
		"tree is not a git id": func(b *boardLog) { b.set("abc", "", ana, "ana") },
		"uppercase tree":       func(b *boardLog) { b.set(strings.ToUpper(strings.Repeat("ab", 20)), "", ana, "ana") },
	} {
		b := newBoardLog()
		set(b)
		if s := b.fold(); s.Flow != nil || len(s.Warnings) != 1 || !strings.HasPrefix(s.Warnings[0], "ignored ") {
			t.Errorf("%s: Flow %+v, warnings %q; want it ignored", name, s.Flow, s.Warnings)
		}
	}
}

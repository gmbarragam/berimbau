package eventlog_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/store"
)

func TestNewestReadsIdsFromPaths(t *testing.T) {
	// id(n) sorts by n. The bodies are junk: Newest reads none.
	id := func(n int) string { return fmt.Sprintf("01%024d", n) }
	const slot = "zz-slot"
	foreign := []string{
		"board/notes.md",
		"board/events/zzz.md",
		"board/events/01ARZ3NDEKTSV4RRFFQ69G5FAV.md", // uppercase
		"cards/zzz/events/zzz.md",
		"cards/zzz/claims/" + id(99) + ".md", // a claim's name is a slot, even one like an id
		"cards/zzz/notes/" + id(99) + ".md",
		"notes/" + id(99) + ".md",
	}
	for _, tc := range []struct {
		name  string
		paths []string
		want  string
	}{
		{"empty store", nil, ""},
		{"the older card has the latest event", []string{
			page.EventPath(id(1), id(1)), page.EventPath(id(2), id(2)), page.EventPath(id(1), id(3)),
		}, id(3)},
		{"a board event newer than every card", []string{
			page.EventPath(id(1), id(1)), page.EventPath(id(2), id(2)), page.BoardEventPath(id(4)),
		}, id(4)},
		{"a claim page", []string{page.EventPath(id(1), id(1)), page.ClaimPath(id(1), slot)}, id(1)},
		{"a card with only a claim page", []string{page.EventPath(id(1), id(1)), page.ClaimPath(id(2), slot)}, id(2)},
		{"foreign paths alone", foreign, ""},
		{"foreign paths among real ones", append([]string{page.EventPath(id(1), id(1))}, foreign...), id(1)},
		{"a foreign card with a real event id", []string{page.EventPath("zzz", id(5))}, id(5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alice, _ := people(t)
			for _, p := range tc.paths {
				must(t, alice.Create(ctx, store.NewPage{Path: p, Body: "junk"}))
			}
			got, err := (&eventlog.Log{Pages: alice}).Newest(ctx)
			must(t, err)
			if got != tc.want {
				t.Fatalf("Newest = %q, want %q", got, tc.want)
			}
		})
	}
}

type unlistable struct{ store.Pages }

func (unlistable) List(context.Context) ([]store.Summary, error) { return nil, store.ErrUnavailable }

func TestNewestReturnsTheListError(t *testing.T) {
	got, err := (&eventlog.Log{Pages: unlistable{}}).Newest(ctx)
	if got != "" || !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("Newest = %q, %v", got, err)
	}
}

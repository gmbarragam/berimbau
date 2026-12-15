package state_test

import (
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

// stall claims a run and ends it not_yet with the HEAD where it was.
func (b *hist) stall(summary string) *hist {
	b.claim(nil).start()
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "not_yet", SameHead: true},
		text: map[string]string{"summary": summary}})
	return b
}

func TestStallCountResets(t *testing.T) {
	ends := func(outcome string, sameHead bool) func(*hist) {
		return func(b *hist) {
			b.claim(nil).start()
			b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: outcome, SameHead: sameHead}})
		}
	}
	again := func(b *hist) {
		b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "not_yet", SameHead: true}})
	}
	for _, tc := range []struct {
		name    string
		after   func(*hist) // after 2 stalls
		stalls  int
		summary string
	}{
		{"2 stalls", func(*hist) {}, 2, "CI pending"},
		{"failed", ends("failed", true), 0, ""},
		{"done", ends("done", true), 0, ""},
		{"needs_human", ends("needs_human", true), 0, ""},
		{"not_yet with a new commit", ends("not_yet", false), 0, ""},
		{"moved", func(b *hist) { b.then(moved("fix")) }, 0, ""},
		{"rejected", func(b *hist) {
			b.then(ev{kind: event.Rejected, actor: ana, author: "ana", text: map[string]string{"reason": "again"},
				data: event.RejectedData{Epoch: b.fold().Epoch, From: "plan", To: "plan"}})
		}, 0, ""},
		{"interrupted", func(b *hist) { b.claim(nil).start().interrupt() }, 2, "CI pending"},
		{"a second run_ended of a closed run", again, 2, "CI pending"},
		{"the run_ended of an orphan", func(b *hist) {
			b.claim(nil).start()
			b.then(stopped)
			again(b)
		}, 2, "CI pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newHist().created().stall("first").stall("  CI pending\nmore")
			tc.after(b)
			if c := b.fold(); c.Stalls != tc.stalls || c.StallSummary != tc.summary {
				t.Errorf("Stalls %d, summary %q, want %d, %q; warnings %q", c.Stalls, c.StallSummary, tc.stalls, tc.summary, c.Warnings)
			}
		})
	}
	t.Run("an event without same_head never counts", func(t *testing.T) {
		b := newHist().running().end("not_yet").claim(nil).start().end("not_yet")
		if c := b.fold(); c.Stalls != 0 || c.Status != state.Idle {
			t.Errorf("card %+v", c)
		}
	})
}

package state_test

import (
	"fmt"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// BenchmarkFoldBoard folds 1000 cards of 20 events each: a person's take and stop, then
// engine steps. "base" is the same history with a Base on each engine decision.
func BenchmarkFoldBoard(b *testing.B) {
	for _, withBase := range []bool{false, true} {
		var hs []eventlog.History
		var bytes int
		for range 1000 {
			h := newHist().created()
			h.add(ev{kind: event.Taken, data: event.TakenData{Scope: "card"}})
			for i := 0; i < 18; i++ {
				e := ev{kind: event.StepEntered, step: fmt.Sprintf("s%d", i), data: event.StepEnteredData{From: "plan"}}
				if withBase {
					h.withBase(e, h.fold().Base())
					bytes += len(h.h.Records[len(h.h.Records)-1].Base) + len(`,"base":""`)
				} else {
					h.add(e)
				}
			}
			hs = append(hs, h.h)
		}
		b.Run(fmt.Sprintf("base=%v", withBase), func(b *testing.B) {
			b.ReportMetric(float64(bytes)/1000, "base-bytes/card")
			b.ReportAllocs()
			for b.Loop() {
				for _, h := range hs {
					if c := state.Fold(h); c.Head == "" {
						b.Fatal("empty fold")
					}
				}
			}
		})
	}
}

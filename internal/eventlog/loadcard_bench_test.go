package eventlog_test

import (
	"fmt"
	"testing"

	"berimbau/internal/event"
)

// BenchmarkCardLookup: what `berimbau card` reads on a fresh process over a file store
// of 50, 200 and 800 cards, before (a Log whose Pages hides Scoper: one List, filtered)
// and after (scoped: the names of the cards, then that card's pages and the board's).
// Each iteration is a fresh Log with no Memo.
func BenchmarkCardLookup(b *testing.B) {
	for _, n := range []int{50, 200, 800} {
		alice, _ := people(b)
		seed := newLog(alice, engine)
		var last event.Event
		for range n {
			e := seed.NewEvent("", "", event.CardCreated, "plan", nil, event.CardCreatedData{Step: "plan"}, map[string]string{"title": "a card"})
			if err := seed.Append(ctx, e); err != nil {
				b.Fatal(err)
			}
			last = e
		}
		ref := last.ID[:len(last.ID)-1]
		b.Run(fmt.Sprintf("before/cards=%d", n), func(b *testing.B) {
			for range b.N {
				if _, _, _, err := newLog(unscoped{alice}, engine).LoadCard(ctx, ref); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("after/cards=%d", n), func(b *testing.B) {
			for range b.N {
				if _, _, _, err := newLog(alice, engine).LoadCard(ctx, ref); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

package eventlog_test

import (
	"testing"

	"berimbau/internal/event"
)

// BenchmarkCardLookup: what `berimbau card` reads on a fresh process over 200 cards,
// before (Resolve + Load + LoadBoard, two Lists) and after (LoadCard, one List). Each
// iteration is a fresh Log, so no Memo is warm.
func BenchmarkCardLookup(b *testing.B) {
	alice, _ := people(b)
	seed := newLog(alice, engine)
	var last event.Event
	for range 200 {
		e := seed.NewEvent("", "", event.CardCreated, "plan", nil, event.CardCreatedData{Step: "plan"}, map[string]string{"title": "a card"})
		if err := seed.Append(ctx, e); err != nil {
			b.Fatal(err)
		}
		last = e
	}
	ref := last.ID[:len(last.ID)-1]
	b.Run("before", func(b *testing.B) {
		for range b.N {
			l := newLog(alice, engine)
			id, err := l.Resolve(ctx, ref)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := l.Load(ctx, id); err != nil {
				b.Fatal(err)
			}
			if _, err := l.LoadBoard(ctx); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("after", func(b *testing.B) {
		for range b.N {
			if _, _, _, err := newLog(alice, engine).LoadCard(ctx, ref); err != nil {
				b.Fatal(err)
			}
		}
	})
}

package eventlog

import (
	"context"
	"strings"

	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/store"
)

// CardsDue reads, in id order, only the cards that may hold an event due accepts, and
// reads no page of any other. An event page is named by its event's id, so its name
// answers. A claim page is named by its slot: claims holds, by page path, the id of the
// event each claim page read before holds, and a card with a claim page not in it is
// read. The second result is claims for the next call: the entries of the claim pages
// still there, and those of the cards read. A claim page that was skipped is not in it.
func (l *Log) CardsDue(ctx context.Context, sc store.Scoper, due func(id string) bool, claims map[string]string) ([]History, map[string]string, error) {
	cards, err := sc.Names(ctx, "cards/")
	if err != nil {
		return nil, nil, err
	}
	var hs []History
	known := map[string]string{}
	for _, card := range cards {
		if !plainName(card) {
			continue
		}
		prefix := "cards/" + card + "/"
		events, err := sc.Names(ctx, prefix+"events/")
		if err != nil {
			return nil, nil, err
		}
		slots, err := sc.Names(ctx, prefix+"claims/")
		if err != nil {
			return nil, nil, err
		}
		read := false
		for _, name := range events {
			id, ok := strings.CutSuffix(name, ".md")
			read = read || ok && ids.Valid(id) && due(id)
		}
		for _, name := range slots {
			path := prefix + "claims/" + name
			id, ok := claims[path]
			if ok {
				known[path] = id
			}
			read = read || !ok || due(id)
		}
		if !read {
			continue
		}
		h, err := l.Load(ctx, card)
		if err != nil {
			return nil, nil, err
		}
		for _, r := range h.Records {
			if _, claim, _, ok := page.ParsePath(r.Path); ok && claim {
				known[r.Path] = r.ID
			}
		}
		hs = append(hs, h)
	}
	return hs, known, nil
}

package engine

import (
	"context"

	"berimbau/internal/eventlog"
)

// Panel is what the panel of every board shows of one board: its Overview, what waits
// for me on it, and the records of the cards that have an inbox item.
type Panel struct {
	Overview Overview
	Inbox    []InboxItem
	Records  map[string][]eventlog.Record // by card
}

// Panel is Overview(false) and Inbox from one snapshot of the board and one Env. It
// writes nothing.
func (e *Engine) Panel(ctx context.Context) (Panel, error) {
	board, cards, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return Panel{}, err
	}
	env, err := e.holdEnv(ctx, board)
	if err != nil {
		return Panel{}, err
	}
	p := Panel{
		Overview: e.overviewOf(ctx, e.viewsOf(ctx, cards, env), env, board, false),
		Inbox:    e.inboxItems(ctx, board, cards, env),
		Records:  map[string][]eventlog.Record{},
	}
	waiting := map[string]bool{}
	for _, it := range p.Inbox {
		waiting[it.Card] = true
	}
	for _, c := range cards {
		if waiting[c.Card.ID] {
			p.Records[c.Card.ID] = c.Records
		}
	}
	return p, nil
}

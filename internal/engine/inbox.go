package engine

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// InboxItem is one thing that waits for me.
type InboxItem struct {
	Kind   string     `json:"kind"` // gate | assigned | held | failed | stopped | needs_take | blocked | flow_behind
	Card   string     `json:"card"` // "" for flow_behind, which is about the board
	Title  string     `json:"title"`
	Step   string     `json:"step"`
	Reason string     `json:"reason"`
	Detail string     `json:"detail"`
	Owner  string     `json:"owner"` // effective owner
	Since  string     `json:"since"` // id of the event that put it here
	At     stamp.Wall `json:"at"`
}

// Inbox is what waits for me, config.identity, newest first by the id of the event that
// put each item there. An event id is causal per card and a wall clock can step back, so
// At orders nothing. It is computed from the log and this checkout's flow, with no lock
// and no write.
func (e *Engine) Inbox(ctx context.Context) ([]InboxItem, error) {
	board, cards, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return nil, err
	}
	env, err := e.holdEnv(ctx, board)
	if err != nil {
		return nil, err
	}
	return e.inboxItems(ctx, board, cards, env), nil
}

// inboxItems is Inbox from a snapshot already read.
func (e *Engine) inboxItems(ctx context.Context, board eventlog.History, cards []foldedCard, env Env) []InboxItem {
	items := []InboxItem{}
	for _, c := range cards {
		items = append(items, e.inboxOf(c.Card, c.Records, env)...)
	}
	if it, ok := e.flowBehindItem(ctx, board); ok {
		items = append(items, it)
	}
	slices.SortStableFunc(items, func(a, b InboxItem) int {
		return cmp.Or(strings.Compare(b.Since, a.Since), strings.Compare(a.Card, b.Card), strings.Compare(a.Kind, b.Kind))
	})
	return items
}

// inboxOf is the items one card gives me: at most one of gate, held, failed and
// stopped, then assigned, needs_take and blocked. A card with a NewerEvent gives only
// blocked, since the commands of the others are refused.
func (e *Engine) inboxOf(c state.Card, records []eventlog.Record, env Env) []InboxItem {
	me := e.d.Config.Identity
	if c.Phase == state.Closed && c.NewerEvent == "" {
		return nil
	}
	owner := c.EffectiveOwner()
	forMe := owner == "" || state.SameLogin(owner, me)
	myCard := state.SameLogin(owner, me) || c.Consent != nil && state.SameLogin(c.Consent.By, me)
	item := func(kind, reason, detail string, since state.Stamp) InboxItem {
		return InboxItem{Kind: kind, Card: c.ID, Title: c.Title, Step: c.Step, Reason: reason, Detail: detail,
			Owner: owner, Since: since.Event, At: since.At}
	}
	if c.NewerEvent != "" {
		if !forMe && !myCard {
			return nil
		}
		since := state.Stamp{Event: c.NewerEvent}
		if i := slices.IndexFunc(records, func(r eventlog.Record) bool { return r.ID == c.NewerEvent }); i >= 0 {
			since.At = records[i].TS
		}
		hold := HoldFor(c, env)
		return []InboxItem{item("blocked", hold.Reason, hold.Detail, since)}
	}
	var items []InboxItem
	switch {
	case c.AtGate() && forMe:
		items = append(items, item("gate", c.Reason, c.Detail, c.Since))
	case c.Status == state.AwaitingHuman && !c.AtGate() && myCard:
		items = append(items, item("held", c.Reason, c.Detail, c.Since))
	case (c.Status == state.Failed || c.Status == state.Stopped) && myCard:
		items = append(items, item(string(c.Status), c.Reason, c.Detail, c.Since))
	}
	if a, ok := assignedToMe(c, records, me); ok {
		items = append(items, item("assigned", a.scope, "assigned by "+cmp.Or(a.set.Author, "an unknown author"), a.set))
	}
	// HoldFor checks consent first: needs_take means no checkout holds a valid consent,
	// and a checkout hold means the card is taken here.
	switch hold := e.holdOf(c, env); {
	case hold != nil && hold.Reason == HoldNeedsTake && forMe:
		items = append(items, item("needs_take", hold.Reason, hold.Detail, c.Since))
	case hold != nil && hold.Reason == HoldCannotRun && forMe:
		items = append(items, item("blocked", hold.Reason, hold.Detail, c.Since))
	case hold != nil && (hold.AboutCheckout() || hold.Reason == HoldFlowChanged):
		since := c.Since
		if f := env.Flow.Active; f != nil && hold.Reason != HoldFlowUnversioned && hold.Reason != HoldFlowDirty {
			since = state.Stamp{Event: f.Event, At: f.At} // the active flow put it here
		}
		items = append(items, item("blocked", hold.Reason, hold.Detail, since))
	case hold != nil && hold.Reason == HoldUsageWait && (forMe || myCard):
		items = append(items, item("blocked", hold.Reason, hold.Detail, c.Since))
	}
	return items
}

type assignment struct {
	scope string
	set   state.Stamp
}

// assignedToMe is the latest assignment of the card to me by someone else that I have
// not acted on since: a record of mine after it acknowledges it.
func assignedToMe(c state.Card, records []eventlog.Record, me string) (assignment, bool) {
	var found []assignment
	if state.SameLogin(c.Owner, me) {
		found = append(found, assignment{"card", c.OwnerSet})
	}
	if state.SameLogin(c.StepAssignee, me) {
		found = append(found, assignment{"step", c.AssigneeSet})
	}
	found = slices.DeleteFunc(found, func(a assignment) bool {
		return state.SameLogin(a.set.Author, me) || slices.ContainsFunc(records, func(r eventlog.Record) bool {
			return r.ID > a.set.Event && mine(r, me)
		})
	})
	if len(found) == 0 {
		return assignment{}, false
	}
	return slices.MaxFunc(found, func(a, b assignment) int { return strings.Compare(a.set.Event, b.set.Event) }), true
}

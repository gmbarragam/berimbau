package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/notify"
	"berimbau/internal/spantrace"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// passBudget is the most one notifier pass spends; what is left waits for the next.
const passBudget = 20 * time.Second

// Notify is one notifier pass: it hands each event this checkout has
// not delivered to the notifiers that want it, at most once. Run it after the project
// lock is released. It skips when another pass holds the notify lock, and the first
// pass here records every event as delivered and delivers nothing. A notifier that
// fails is logged and reported as a warning, never retried: the same notification
// twice is worse than one missed, since the inbox still shows the card.
func (e *Engine) Notify(ctx context.Context) (warnings []string, err error) {
	dir := notifyDir(e.d.Root)
	ns := e.d.Config.Notifiers
	if len(ns) == 0 {
		// Without notifiers the cursor would go stale; turning one on must not
		// replay what happened meanwhile.
		return nil, notify.Remove(dir)
	}
	unlock, err := lock(ctx, notifyLock, filepath.Join(dir, ".lock"), 0)
	if errors.Is(err, errLockHeld) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer unlock()
	cur, found, err := notify.Read(dir)
	if err != nil {
		return nil, err
	}
	due, err := e.dueEvents(ctx, cur)
	if err != nil {
		return nil, err
	}
	if !found {
		for _, d := range due {
			cur.Mark(d.ID)
		}
		return nil, cur.Write(dir)
	}
	me := e.d.Config.Identity
	end := time.Now().Add(passBudget)
	for _, d := range due {
		var sends []delivery
		for _, n := range ns {
			if why := d.why(n, me); why != "" {
				sends = append(sends, delivery{n, why})
			}
		}
		if len(sends) == 0 {
			cur.Mark(d.ID)
			continue
		}
		if time.Now().After(end) {
			break
		}
		cur.Mark(d.ID)
		if err := cur.Write(dir); err != nil {
			return warnings, err
		}
		e.at("before notifier exec")
		for _, s := range sends {
			if err := e.send(ctx, d, s); err != nil {
				warnings = append(warnings, e.notifyFailed(dir, s.n.Name, d.ID, err))
			}
			e.at("after notifier exec")
		}
	}
	return warnings, cur.Write(dir)
}

func notifyDir(root string) string { return filepath.Join(runsDir(root), "notify") }

// notifyFailed logs a failed delivery and returns the warning about it.
func (e *Engine) notifyFailed(dir, name, id string, failure error) string {
	w := fmt.Sprintf("notifier %s: event %s: %v (see %s)", name, id, failure, notify.LogPath(dir, name))
	if err := notify.LogFailure(dir, name, e.d.Clock.Now(), id, failure); err != nil {
		w += fmt.Sprintf("; writing the log failed: %v", err)
	}
	return w
}

// candidate is an event still to be delivered, with its card as folded now; nil for a
// board event.
type candidate struct {
	eventlog.Record
	card *state.Card
}

type delivery struct {
	n   config.Notifier
	why string
}

// dueEvents is every card and board event cur has not delivered, in id order.
func (e *Engine) dueEvents(ctx context.Context, cur notify.Cursor) ([]candidate, error) {
	l := e.log()
	var snap eventlog.Snapshot
	var err error
	if sc, ok := store.ScopeOf(l.Pages); ok {
		snap, err = e.dueSnapshot(ctx, l, sc, cur)
	} else {
		snap, err = l.Snapshot(ctx)
	}
	if err != nil {
		return nil, err
	}
	var due []candidate
	add := func(h eventlog.History, c *state.Card) {
		for _, r := range h.Records {
			if cur.Due(r.ID) {
				due = append(due, candidate{r, c})
			}
		}
	}
	for _, h := range snap.Cards {
		c := state.Fold(h)
		add(h, &c)
	}
	add(snap.Board, nil)
	slices.SortFunc(due, func(a, b candidate) int { return strings.Compare(a.ID, b.ID) })
	return due, nil
}

// dueSnapshot is Snapshot without a full List: the board's events, and only the cards
// with an event cur may not have delivered.
func (e *Engine) dueSnapshot(ctx context.Context, l *eventlog.Log, sc store.Scoper, cur notify.Cursor) (eventlog.Snapshot, error) {
	board, err := l.LoadBoard(ctx)
	if err != nil {
		return eventlog.Snapshot{}, err
	}
	dir := notifyDir(e.d.Root)
	known := notify.ReadClaims(dir)
	cards, claims, err := l.CardsDue(ctx, sc, cur.Due, known)
	if err != nil {
		return eventlog.Snapshot{}, err
	}
	if !maps.Equal(known, claims) {
		// No delivery state, so it may be written before the cursor.
		if err := notify.WriteClaims(dir, claims); err != nil {
			return eventlog.Snapshot{}, err
		}
	}
	return eventlog.Snapshot{Board: board, Cards: cards}, nil
}

// why is the reason n gets the event, or "" when it does not.
func (d candidate) why(n config.Notifier, me string) string {
	if !n.Wants(d.Kind) || !n.Self && mine(d.Record, me) {
		return ""
	}
	if w := d.about(me); w != "" {
		return w
	}
	if n.About == "all" {
		return "all"
	}
	return ""
}

// about is how the event concerns me: a board event, a gate I may decide, an
// assignment to me, or my card (I own it or consented to it). "" when it does not.
func (d candidate) about(me string) string {
	c := d.card
	switch {
	case c == nil:
		return "board"
	case d.Kind == event.Parked && parkedAt(d.Record) == state.ReasonGate && c.MayDecide(me):
		return "gate_owner"
	case d.Kind == event.Assigned && state.SameLogin(assignedTo(d.Record), me):
		return "assignee"
	case state.SameLogin(c.EffectiveOwner(), me):
		return "owner"
	case c.Consent != nil && state.SameLogin(c.Consent.By, me):
		return "consent"
	}
	return ""
}

func parkedAt(r eventlog.Record) string {
	var d event.ParkedData
	json.Unmarshal(r.Data, &d)
	return d.Reason
}

func assignedTo(r eventlog.Record) string {
	var d event.AssignedData
	json.Unmarshal(r.Data, &d)
	return d.To
}

// mine reports whether me wrote r as a person. The engine's events are nobody's,
// even when the store records the person whose tick wrote them as the author.
func mine(r eventlog.Record, me string) bool {
	return r.Actor.Kind == event.ActorHuman && state.SameLogin(cmp.Or(r.Author, r.Actor.ID), me)
}

type notifyCard struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Step           string `json:"step"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
	EffectiveOwner string `json:"effective_owner"`
	Detail         string `json:"detail"`
}

// send hands d to one notifier, telling it which board: the project's real root is in
// the payload, in BERIMBAU_PROJECT and is where the notifier runs.
func (e *Engine) send(ctx context.Context, d candidate, s delivery) error {
	board := boards.Real(e.d.Root)
	_, sp := spantrace.Start(ctx, spantrace.NotifyProcess)
	err := notify.Run(s.n, board, d.payload(s, board))
	sp.Add(spantrace.Exit, spantrace.ExitCode(err))
	sp.End()
	return err
}

// payload is the JSON object a notifier reads on stdin.
func (d candidate) payload(s delivery, board string) []byte {
	p := struct {
		Notify   int               `json:"notify"`
		Notifier string            `json:"notifier"`
		Why      string            `json:"why"`
		Card     *notifyCard       `json:"card"`
		Event    event.Event       `json:"event"`
		Author   string            `json:"author"`
		Text     map[string]string `json:"text"`
		Board    string            `json:"board"`
	}{Notify: 1, Notifier: s.n.Name, Why: s.why, Event: d.Event, Author: d.Author, Text: d.Text, Board: board}
	if p.Text == nil {
		p.Text = map[string]string{}
	}
	if c := d.card; c != nil {
		p.Card = &notifyCard{c.ID, c.Title, c.Step, string(c.Status), c.Reason, c.EffectiveOwner(), c.Detail}
	}
	b, err := json.Marshal(p)
	if err != nil {
		panic(fmt.Sprintf("engine: notifier payload: %v", err))
	}
	return b
}

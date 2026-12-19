package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// foldedCard is a card as the readers of folds see it: its id and its fold. They never
// ask for its records.
type foldedCard struct {
	ID   string
	Card state.Card
	// Records are the card's, or nil when it was not read: a closed card with nothing
	// newer than this engine, which no reader asks records of.
	Records []eventlog.Record
}

// foldFn is the fold the file of closed cards stores the output of; a test changes it.
var foldFn = state.Fold

// FoldVersion names the fold: a hash of what it makes of a fixed history (open, claim,
// run, a check, back, close) and of the file's format. A changed fold changes it with no
// number to bump; the file of another version is ignored and rewritten.
func FoldVersion() string {
	out, _ := json.Marshal(foldFn(fixedHistory()))
	sum := sha256.Sum256(append(out, []byte("\nformat "+strconv.Itoa(eventlog.ClosedFormat))...))
	return hex.EncodeToString(sum[:8])
}

// fixedHistory is a card that is opened, claimed, run, checked, moved on and back, and
// cancelled, with every guard of the fold met.
func fixedHistory() eventlog.History {
	card := "01fold00000000000000000000"
	at := func(i int) string { return "01fold0000000000000000" + strconv.Itoa(1000+i) }
	run := at(2) // the claim's id names the run
	human := event.Actor{Kind: event.ActorHuman, ID: "ana", Machine: "m"}
	eng := event.Actor{Kind: event.ActorEngine, ID: "tick", Machine: "m", Checkout: "c"}
	var h eventlog.History
	h.Card = card
	add := func(k event.Kind, step string, actor event.Actor, r *string, data any) {
		raw, _ := json.Marshal(data)
		h.Records = append(h.Records, eventlog.Record{Event: event.Event{ID: at(len(h.Records)), Card: card, Kind: k, Step: step, Run: r, Actor: actor, Data: raw}, Author: actor.ID})
	}
	add(event.CardCreated, "build", human, nil, event.CardCreatedData{Step: "build", StepOwner: "ana"})
	add(event.StepEntered, "build", eng, nil, event.StepEnteredData{From: "", Cause: "created"})
	add(event.Claimed, "build", eng, &run, event.ClaimedData{Slot: at(1) + "-1", Agent: "a", Entry: 1, Attempt: 1})
	add(event.RunStarted, "build", eng, &run, event.RunStartedData{Agent: "a", Attempt: 1})
	add(event.RunEnded, "build", eng, &run, event.RunEndedData{Outcome: "done", Agent: "a", Attempt: 1})
	add(event.CheckResult, "build", eng, &run, event.CheckResultData{Phase: "exit", Entry: 1, ForRun: &run, CheckRun: event.CheckRun{Check: "t", Outcome: "pass"}})
	add(event.Moved, "plan", human, nil, event.MovedData{From: "build", To: "plan"})
	add(event.Moved, "build", human, nil, event.MovedData{From: "plan", To: "build"})
	add(event.CardDone, "build", eng, nil, event.CardDoneData{})
	add(event.Cancelled, "build", human, nil, event.CancelledData{})
	return h
}

// closedFold is what the log's file of closed cards needs of the fold: a card is kept
// when it is closed and nothing newer than this engine is in it, since its readers then
// ask for records.
func closedFold() eventlog.Fold {
	return eventlog.Fold{Version: FoldVersion(), Closed: func(h eventlog.History) (json.RawMessage, bool) {
		c := foldFn(h)
		if c.Phase != state.Closed || c.NewerEvent != "" {
			return nil, false
		}
		b, err := json.Marshal(c)
		return b, err == nil
	}}
}

// foldedSnapshot is the board's history and the fold of every card, in id order. A closed
// card whose entry in the Log's Closed file the store vouches for is not read.
func foldedSnapshot(ctx context.Context, l *eventlog.Log, memo *eventlog.Memo) (eventlog.History, []foldedCard, error) {
	snap, err := l.SnapshotFolded(ctx, closedFold())
	if err != nil {
		return eventlog.History{}, nil, err
	}
	cards := make([]foldedCard, len(snap.Cards))
	for i, fc := range snap.Cards {
		cards[i].ID = fc.Card
		if fc.Cached != nil {
			if err := json.Unmarshal(fc.Cached, &cards[i].Card); err == nil {
				continue
			}
			// A stored fold that does not decode: read the card.
			h, err := l.Load(ctx, fc.Card)
			if err != nil {
				return eventlog.History{}, nil, err
			}
			fc.History = h
		}
		h := fc.History
		cards[i].Records = h.Records
		cards[i].Card = memo.Derived(h, func() any { return foldFn(h) }).(state.Card)
	}
	return snap.Board, cards, nil
}

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

// FoldVersion names the fold: a hash of the file's format and of what the fold makes of a
// fixed history after each of its events. A later event hides much of what an earlier one
// set, so the last state alone would miss most changes. A changed fold changes it with no
// number to bump; the file of another version is ignored and rewritten.
func FoldVersion() string {
	h := fixedHistory()
	sum := sha256.New()
	fmt.Fprintf(sum, "format %d\n", eventlog.ClosedFormat)
	for n := range h.Records {
		c, _ := json.Marshal(foldFn(eventlog.History{Card: h.Card, Records: h.Records[:n+1]}))
		sum.Write(append(c, '\n'))
	}
	return hex.EncodeToString(sum.Sum(nil)[:8])
}

// fixedHistory is a card that meets every kind of card event once or more, each one
// accepted by the fold.
func fixedHistory() eventlog.History {
	human := event.Actor{Kind: event.ActorHuman, ID: "ana", Machine: "m", Checkout: "c"}
	eng := event.Actor{Kind: event.ActorEngine, ID: "tick", Machine: "m", Checkout: "c"}
	h := eventlog.History{Card: "01fold00000000000000000000"}
	// add appends an event and returns its id.
	add := func(k event.Kind, step string, run *string, data any, text map[string]string) string {
		id := "01fold0000000000000000" + strconv.Itoa(1000+len(h.Records))
		if k == event.Claimed {
			run = &id // the claim's id names the run
		}
		actor := eng
		if k == event.CardCreated || k.People() {
			actor = human
		}
		raw, _ := json.Marshal(data)
		h.Records = append(h.Records, eventlog.Record{
			Event:  event.Event{ID: id, Card: h.Card, Kind: k, Step: step, Run: run, Actor: actor, Data: raw, Text: text},
			Author: actor.ID,
		})
		return id
	}
	visit := add(event.CardCreated, "build", nil, event.CardCreatedData{Step: "build", StepOwner: "ana"}, map[string]string{"title": "t", "body": "b"})
	add(event.Assigned, "build", nil, event.AssignedData{To: "ana", Scope: "card", Epoch: visit}, nil)
	add(event.Taken, "build", nil, event.TakenData{Scope: "card", Flow: "f", Epoch: visit}, nil)
	steer := add(event.Steered, "build", nil, event.SteeredData{}, map[string]string{"message": "s"})
	add(event.Allowed, "build", nil, event.AllowedData{Paths: []string{".berimbau/a"}}, nil)

	lost := add(event.Claimed, "build", nil, event.ClaimedData{Slot: visit + "-1", Agent: "a", Entry: 1, Attempt: 1}, nil)
	add(event.RunStarted, "build", &lost, event.RunStartedData{Agent: "a", Attempt: 1}, nil)
	add(event.Interrupted, "build", &lost, event.InterruptedData{Reason: "lost", Agent: "a", ResumeHex: "ab"}, map[string]string{"detail": "d"})
	run := add(event.Claimed, "build", nil, event.ClaimedData{Slot: visit + "-2", Agent: "a", Entry: 1, Attempt: 1, ResumeOf: &lost, Steers: []string{steer}}, nil)
	add(event.Resumed, "build", &run, event.RunStartedData{Agent: "a", Attempt: 1, ResumeOf: &lost}, nil)
	add(event.RunEnded, "build", &run, event.RunEndedData{Outcome: "needs_human", Agent: "a", Attempt: 1}, map[string]string{"summary": "q"})
	add(event.Approved, "build", nil, event.ApprovedData{Epoch: visit, Run: &run, FingerprintHex: "ab"}, map[string]string{"note": "n"})
	add(event.CheckResult, "build", &run, event.CheckResultData{Phase: "exit", Entry: 1, ForRun: &run, CheckRun: event.CheckRun{Check: "t", Outcome: "pass"}}, nil)

	visit = add(event.StepEntered, "review", nil, event.StepEnteredData{From: "build", StepOwner: "ana"}, nil)
	add(event.Parked, "review", nil, event.ParkedData{Status: string(state.AwaitingHuman), Reason: "r"}, map[string]string{"detail": "d"})
	add(event.Rejected, "review", nil, event.RejectedData{Epoch: visit, From: "review", To: "build"}, map[string]string{"reason": "r"})
	add(event.Stopped, "build", nil, event.StoppedData{}, nil)
	visit = add(event.Moved, "build", nil, event.MovedData{From: "build", To: "review"}, nil)
	refused := add(event.Claimed, "review", nil, event.ClaimedData{Slot: visit + "-1", Agent: "a", Entry: 1, Attempt: 1}, nil)
	add(event.RunLimited, "review", &refused, event.RunEndedData{Outcome: event.OutcomeLimited, Agent: "a", Attempt: 1}, nil)
	add(event.CardDone, "review", nil, event.CardDoneData{}, nil)
	add(event.Cancelled, "review", nil, event.CancelledData{}, nil)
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

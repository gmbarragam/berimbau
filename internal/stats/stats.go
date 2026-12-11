// Package stats counts what happened on a board in a time window, from its events
// and from the git history of main. It is pure: the caller passes the histories in.
package stats

import (
	"encoding/json"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// Window is the span counted, both ends included. To is now.
type Window struct{ From, To time.Time }

// Since is the window of length d that ends at now. To is what the reader is told;
// membership reads only From (Window.Has).
func Since(now time.Time, d time.Duration) Window { return Window{From: now.Add(-d), To: now} }

// Counts is what happened in a window. A card is never counted as a whole: each event
// counts on its own time.
type Counts struct {
	Created, Done, Cancelled int
	Runs                     int            // run_started events (resumed is not a new run)
	RunsPerCard              map[string]int // card id -> run_started; only cards with at least 1
	Rejections, Moves, Stops int            // a person stepping in
	AttemptsExhausted        int            // parked events with reason attempts_exhausted
	Reverts                  []Revert       // set by the caller from Reverts
	AutoMerges               int            // set by the caller from Reverts
}

// Revert is a commit on main that undoes an auto-merge.
type Revert struct {
	Commit, Of string // the revert's sha, the auto-merge's sha
	PR         string // "#n" or "?"
	Date       time.Time
}

// ReasonAttemptsExhausted is the reason of a parked event whose card ran out of attempts.
const ReasonAttemptsExhausted = "attempts_exhausted"

// CardsWithRuns is the number of cards that started a run in the window.
func (c Counts) CardsWithRuns() int { return len(c.RunsPerCard) }

// MaxRunsPerCard is the most runs one card started in the window.
func (c Counts) MaxRunsPerCard() int {
	m := 0
	for _, n := range c.RunsPerCard {
		m = max(m, n)
	}
	return m
}

// Has reports whether a stored stamp falls inside the window. It is the one place a
// stored stamp is compared to the clock. Only From bounds it: nothing is written after
// the command reads the clock, but WSL2 steps the wall clock back, so a record written
// just before can carry a stamp after To.
func (w Window) Has(r eventlog.Record) bool { return inWindow(r.TS.WallClock(), w) }

// Count reads each record's kind and time; a record counts once per event id, only
// inside w. A people kind counts only from a human who is the store's author, as the
// fold accepts it.
func Count(hs []eventlog.History, w Window) Counts {
	c := Counts{RunsPerCard: map[string]int{}}
	seen := map[string]bool{}
	for _, h := range hs {
		for _, r := range h.Records {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			if !w.Has(r) || (r.Kind.People() && !ByPerson(r)) {
				continue
			}
			switch r.Kind {
			case event.CardCreated:
				c.Created++
			case event.CardDone:
				c.Done++
			case event.Cancelled:
				c.Cancelled++
			case event.RunStarted:
				c.Runs++
				c.RunsPerCard[r.Card]++
			case event.Rejected:
				c.Rejections++
			case event.Moved:
				c.Moves++
			case event.Stopped:
				c.Stops++
			case event.Parked:
				if parkedReason(r) == ReasonAttemptsExhausted {
					c.AttemptsExhausted++
				}
			}
		}
	}
	return c
}

// ByPerson is the fold's rule for a people kind: a human actor who is the store's author.
func ByPerson(r eventlog.Record) bool {
	return r.Actor.Kind == event.ActorHuman && (r.Author == "" || state.SameLogin(r.Actor.ID, r.Author))
}

func parkedReason(r eventlog.Record) string {
	var d event.ParkedData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		return ""
	}
	return d.Reason
}

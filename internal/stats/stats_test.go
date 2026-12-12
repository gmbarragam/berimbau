package stats_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
	"berimbau/internal/stats"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

var window = stats.Since(now, 7*24*time.Hour)

var seq int

// rec is one record of card at t. who is "human" unless a test says otherwise.
func rec(card string, k event.Kind, t time.Time, data any) eventlog.Record {
	seq++
	raw := json.RawMessage("{}")
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	return eventlog.Record{Event: event.Event{
		ID: fmt.Sprintf("e%04d", seq), TS: stamp.Of(t), Card: card, Kind: k,
		Actor: event.Actor{Kind: event.ActorHuman, ID: "github:ana"}, Data: raw,
	}, Author: "ana"}
}

func hist(card string, rs ...eventlog.Record) eventlog.History {
	return eventlog.History{Card: card, Records: rs}
}

func TestCountEmptyStore(t *testing.T) {
	c := stats.Count(nil, window)
	if c.Created+c.Done+c.Cancelled+c.Runs+c.Rejections+c.Moves+c.Stops+c.AttemptsExhausted+c.AutoMerges != 0 ||
		len(c.RunsPerCard) != 0 || len(c.Reverts) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestCountWindowBounds(t *testing.T) {
	h := hist("c",
		rec("c", event.CardCreated, window.From, nil),
		rec("c", event.CardCreated, window.From.Add(-time.Second), nil),
		rec("c", event.CardCreated, window.To, nil),
		rec("c", event.CardCreated, window.To.Add(time.Second), nil),
	)
	// After To counts: WSL2 steps the wall clock back, so a record written before the
	// command read the clock can carry a later stamp (TestStatsJSONShape lost two cards
	// to a 6 s step).
	if c := stats.Count([]eventlog.History{h}, window); c.Created != 3 {
		t.Fatalf("created %d, want 3 (all but the one before From)", c.Created)
	}
}

func TestCardOutsideWindowNotCounted(t *testing.T) {
	old := now.Add(-30 * 24 * time.Hour)
	hs := []eventlog.History{
		hist("a", rec("a", event.CardCreated, old, nil), rec("a", event.CardDone, old.Add(time.Hour), nil)),
		hist("b", rec("b", event.CardCreated, now.Add(-2*time.Hour), nil), rec("b", event.CardDone, now.Add(-time.Hour), nil)),
		hist("c", rec("c", event.CardCreated, old, nil), rec("c", event.CardDone, now.Add(-time.Hour), nil)),
	}
	if c := stats.Count(hs, window); c.Created != 1 || c.Done != 2 {
		t.Fatalf("created %d done %d, want 1 and 2", c.Created, c.Done)
	}
}

func TestRunsPerCard(t *testing.T) {
	in, out := now.Add(-time.Hour), now.Add(-20*24*time.Hour)
	hs := []eventlog.History{
		hist("a", rec("a", event.RunStarted, in, nil), rec("a", event.RunStarted, in, nil),
			rec("a", event.Resumed, in, nil), rec("a", event.RunStarted, in, nil)),
		hist("b", rec("b", event.RunStarted, in, nil)),
		hist("c", rec("c", event.RunStarted, out, nil), rec("c", event.RunStarted, out, nil)),
	}
	c := stats.Count(hs, window)
	if c.Runs != 4 || c.CardsWithRuns() != 2 || c.MaxRunsPerCard() != 3 {
		t.Fatalf("runs %d over %d cards, max %d; want 4, 2, 3", c.Runs, c.CardsWithRuns(), c.MaxRunsPerCard())
	}
}

func TestPeopleStepsIn(t *testing.T) {
	in, out := now.Add(-time.Hour), now.Add(-20*24*time.Hour)
	agent := rec("a", event.Rejected, in, nil)
	agent.Actor = event.Actor{Kind: event.ActorAgent, ID: "reviewer"}
	stranger := rec("a", event.Stopped, in, nil)
	stranger.Author = "bob"
	h := hist("a",
		rec("a", event.Rejected, in, nil), rec("a", event.Rejected, in, nil), rec("a", event.Rejected, out, nil),
		rec("a", event.Moved, in, nil),
		rec("a", event.Stopped, in, nil), rec("a", event.Stopped, in, nil), rec("a", event.Stopped, in, nil),
		agent, stranger)
	c := stats.Count([]eventlog.History{h}, window)
	if c.Rejections != 2 || c.Moves != 1 || c.Stops != 3 {
		t.Fatalf("rejections %d moves %d stops %d, want 2 1 3", c.Rejections, c.Moves, c.Stops)
	}
}

func TestAttemptsExhausted(t *testing.T) {
	in := now.Add(-time.Hour)
	p := func(card, reason string) eventlog.Record {
		return rec(card, event.Parked, in, event.ParkedData{Status: "failed", Reason: reason})
	}
	hs := []eventlog.History{
		hist("a", p("a", "attempts_exhausted")), hist("b", p("b", "attempts_exhausted")), hist("c", p("c", "needs_human")),
	}
	if c := stats.Count(hs, window); c.AttemptsExhausted != 2 {
		t.Fatalf("attempts exhausted %d, want 2", c.AttemptsExhausted)
	}
}

func TestCancelledAndDone(t *testing.T) {
	in := now.Add(-time.Hour)
	done := rec("a", event.CardDone, in, nil)
	hs := []eventlog.History{
		hist("a", done, done),
		hist("b", rec("b", event.Cancelled, in, nil)),
	}
	if c := stats.Count(hs, window); c.Done != 1 || c.Cancelled != 1 {
		t.Fatalf("done %d cancelled %d, want 1 and 1", c.Done, c.Cancelled)
	}
}

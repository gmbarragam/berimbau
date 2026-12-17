package otel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

// card builds one card's history, one event a minute.
type card struct {
	h eventlog.History
	n int
}

func (c *card) add(k event.Kind, step string, run *string, data any) string {
	c.n++
	id := "e" + strconv.Itoa(100+c.n)
	if k == event.CardCreated {
		c.h.Card = id
	}
	raw, _ := json.Marshal(data)
	actor := event.ActorEngine
	if k.People() {
		actor = event.ActorHuman
	}
	c.h.Records = append(c.h.Records, eventlog.Record{Event: event.Event{ID: id, Card: c.h.Card, Kind: k, Step: step, Run: run,
		TS: stamp.Of(t0.Add(time.Duration(c.n) * time.Minute)), Data: raw, Flow: "tree1",
		Actor: event.Actor{Kind: actor, Machine: "host1", Checkout: "c0"}}})
	return id
}

// attempt is a claim and its run's end.
func (c *card) attempt(step, run, outcome string, n int) {
	c.add(event.Claimed, step, &run, event.ClaimedData{Slot: c.h.Card + "-" + strconv.Itoa(n), Agent: "coder", Attempt: n})
	c.add(event.RunEnded, step, &run, event.RunEndedData{Outcome: outcome, Agent: "coder", Attempt: n,
		StartedAt: stamp.Of(t0), EndedAt: stamp.Of(t0.Add(90 * time.Second))})
}

// sample is two visits, a timeout and its retry, a check and a park, then done.
func sample() *card {
	c := &card{}
	c.add(event.CardCreated, "build", nil, event.CardCreatedData{Step: "build"})
	c.attempt("build", "r1", "timeout", 1)
	c.attempt("build", "r2", "done", 2)
	forRun := "r2"
	c.add(event.CheckResult, "build", &forRun, event.CheckResultData{Phase: "exit", ForRun: &forRun,
		CheckRun: event.CheckRun{Check: "tests", Outcome: "pass", Ms: 2000}})
	c.add(event.StepEntered, "review", nil, event.StepEnteredData{From: "build"})
	c.add(event.Parked, "review", nil, event.ParkedData{Status: "awaiting_human", Reason: "no_agent_matched"})
	return c
}

func describe(spans []Span) []string {
	name := map[string]string{}
	for _, s := range spans {
		name[s.SpanID] = s.Kind
	}
	var out []string
	for _, s := range spans {
		parent := name[s.ParentID]
		if parent == "" && s.ParentID != "" {
			parent = "open"
		}
		r, _ := s.Attrs["cicd.pipeline.task.run.result"].(string)
		if p, ok := s.Attrs["cicd.pipeline.result"].(string); ok {
			r = p
		}
		out = append(out, strings.Join([]string{s.Kind, s.Name, parent, r, s.Start.Format("15:04:05"), s.End.Format("15:04:05")}, "|"))
	}
	return out
}

func warnings(t *testing.T, h eventlog.History) {
	t.Helper()
	if w := state.Fold(h).Warnings; len(w) > 0 {
		t.Fatalf("the history is refused: %v", w)
	}
}

func TestTraceOfCard(t *testing.T) {
	c := sample()
	c.add(event.Moved, "review", nil, event.MovedData{From: "review", To: "ship"})
	c.add(event.CardDone, "ship", nil, event.CardDoneData{})
	warnings(t, c.h)
	runs := t.TempDir()
	dir := filepath.Join(runs, c.h.Card, "r1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	load := 2.5
	if err := contract.WriteExit(dir, contract.Exit{TimedOut: true, Resources: &contract.Resources{UserMs: 1500, PeakRSSBytes: 4096, Load1Start: &load}}); err != nil {
		t.Fatal(err)
	}
	spans := Source{Board: "/x/myboard", Runs: runs}.Spans(c.h)
	got := strings.Join(describe(spans), "\n")
	want := strings.Join([]string{
		"run|run build|step|timeout|10:00:00|10:01:30",
		"run|run build|step|success|10:00:00|10:01:30",
		"check|tests|step|success|10:05:58|10:06:00",
		"step|build|card|success|10:01:00|10:07:00",
		"parked|parked|step||10:08:00|10:08:00",
		"step|review|card|failure|10:07:00|10:09:00",
		"step|ship|card|success|10:09:00|10:10:00",
		"card|card||success|10:01:00|10:10:00",
	}, "\n")
	if got != want {
		t.Errorf("spans:\n%s\nwant:\n%s", got, want)
	}
	first := spans[0].Attrs
	for k, v := range map[string]any{"cicd.pipeline.name": "myboard", "host.name": "host1", "berimbau.attempt": int64(1),
		"berimbau.run.timed_out": true, "berimbau.run.cpu.user_s": 1.5, "berimbau.run.memory.peak_bytes": int64(4096),
		"berimbau.machine.load1_start": 2.5} {
		if first[k] != v {
			t.Errorf("%s = %v, want %v", k, first[k], v)
		}
	}
	if _, ok := first["berimbau.machine.load1_end"]; ok {
		t.Error("an unread load has a key")
	}
}

// A move or a cancel during a run comes before its run_ended: the run stays in the
// visit that claimed it.
func TestRunEndedAfterItsVisit(t *testing.T) {
	for name, tc := range map[string]struct {
		kind    event.Kind
		data    any
		outcome string
	}{
		"moved":     {event.Moved, event.MovedData{From: "build", To: "review"}, "superseded"},
		"cancelled": {event.Cancelled, event.CancelledData{}, "cancelled"},
	} {
		c := &card{}
		c.add(event.CardCreated, "build", nil, event.CardCreatedData{Step: "build"})
		run := "r1"
		c.add(event.Claimed, "build", &run, event.ClaimedData{Slot: c.h.Card + "-1", Agent: "coder", Attempt: 1})
		c.add(tc.kind, "build", nil, tc.data)
		c.add(event.RunEnded, "build", &run, event.RunEndedData{Outcome: tc.outcome, Agent: "coder", Attempt: 1})
		warnings(t, c.h)
		var visit, got Span
		for _, s := range (Source{}).Spans(c.h) {
			switch {
			case s.Kind == KindRun:
				got = s
			case s.Kind == KindStep && s.Name == "build":
				visit = s
			}
		}
		if got.Name != "run build" || got.Attrs["cicd.pipeline.task.name"] != "build" || got.ParentID != visit.SpanID {
			t.Errorf("%s: run %q, task %v, parent %s, want the build visit %s", name, got.Name,
				got.Attrs["cicd.pipeline.task.name"], got.ParentID, visit.SpanID)
		}
		if r := got.Attrs["cicd.pipeline.task.run.result"]; r != resultCancellation {
			t.Errorf("%s: result %v, want cancellation", name, r)
		}
		if w := Remote([]Span{got})[0].Attrs["berimbau.outcome"]; w != tc.outcome {
			t.Errorf("%s: remote outcome %v", name, w)
		}
	}
}

func TestSpanIDsAreStable(t *testing.T) {
	c := sample()
	c.add(event.Cancelled, "review", nil, event.CancelledData{})
	warnings(t, c.h)
	ids := func() (out []string) {
		for _, s := range (Source{Runs: t.TempDir()}).Spans(c.h) {
			out = append(out, s.TraceID+s.SpanID)
		}
		return out
	}
	a, b := ids(), ids()
	if strings.Join(a, " ") != strings.Join(b, " ") {
		t.Errorf("ids differ: %v and %v", a, b)
	}
	// notify reads the history as it stands after an event, and posts what it closed.
	var live []string
	for i, r := range c.h.Records {
		for _, s := range (Source{}).Spans(eventlog.History{Card: c.h.Card, Records: c.h.Records[:i+1]}) {
			if s.Closer == r.ID {
				live = append(live, s.TraceID+s.SpanID)
			}
		}
	}
	if strings.Join(a, " ") != strings.Join(live, " ") {
		t.Errorf("notify gives %v, replay %v", live, a)
	}
}

func TestOpenCardHasNoRootSpan(t *testing.T) {
	c := sample()
	warnings(t, c.h)
	got := strings.Join(describe(Source{}.Spans(c.h)), "\n")
	if !strings.Contains(got, "parked|parked|open|") || strings.Contains(got, "card|card") || strings.Contains(got, "step|review") {
		t.Errorf("spans:\n%s", got)
	}
}

func TestReopenedCardKeepsTraceID(t *testing.T) {
	c := sample()
	c.add(event.CardDone, "review", nil, event.CardDoneData{})
	c.add(event.Moved, "review", nil, event.MovedData{From: "review", To: "build"})
	c.add(event.CardDone, "build", nil, event.CardDoneData{})
	warnings(t, c.h)
	visits, traces, roots := map[string]int{}, map[string]bool{}, map[string]bool{}
	for _, s := range (Source{}).Spans(c.h) {
		traces[s.TraceID] = true
		switch s.Kind {
		case KindStep:
			visits[s.SpanID]++
		case KindCard:
			roots[s.SpanID] = true
		}
	}
	if len(traces) != 1 || len(roots) != 1 || len(visits) != 3 {
		t.Errorf("traces %d, roots %d, visits %v", len(traces), len(roots), visits)
	}
	for id, n := range visits {
		if n != 1 {
			t.Errorf("visit %s appears %d times", id, n)
		}
	}
}

func TestClockStepBack(t *testing.T) {
	s := span(KindRun, t0, t0.Add(-time.Hour))
	if !s.End.Equal(s.Start) {
		t.Errorf("start %v end %v", s.Start, s.End)
	}
}

func TestOldExitWithoutResources(t *testing.T) {
	c := sample()
	runs := t.TempDir()
	dir := filepath.Join(runs, c.h.Card, "r1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"code":0,"signal":"","err":"","timed_out":false,"stopped":false,"killed":false,"ended_at":"2026-12-13T10:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, contract.ExitFile), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	a := Source{Runs: runs}.Spans(c.h)[0].Attrs
	if _, ok := a["berimbau.run.timed_out"]; !ok {
		t.Fatal("the old exit.json was not read")
	}
	for k := range a {
		if strings.HasPrefix(k, "berimbau.run.cpu") || strings.HasPrefix(k, "berimbau.run.memory") {
			t.Errorf("resource attribute %s from an exit.json without any", k)
		}
	}
}

func TestEndpointMustBeLoopback(t *testing.T) {
	for _, u := range []string{"http://example.com:4318", "http://10.0.0.1:4318", "http://127.0.0.1.example.com", "ftp://127.0.0.1"} {
		if Loopback(u) == nil {
			t.Errorf("%s accepted", u)
		}
	}
	for _, u := range []string{DefaultEndpoint, "http://localhost:1", "http://[::1]:4318"} {
		if err := Loopback(u); err != nil {
			t.Error(err)
		}
	}
	followed := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer other.Close()
	redirect := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	if err := Send(context.Background(), redirect.URL, []Span{span(KindRun, t0, t0)}, true); err == nil || followed {
		t.Errorf("redirect: err %v, followed %v", err, followed)
	}
}

func TestEndpointDown(t *testing.T) {
	s := httptest.NewServer(nil)
	s.Close()
	began := time.Now()
	if err := Send(context.Background(), s.URL, []Span{span(KindRun, t0, t0)}, true); err == nil {
		t.Error("no error with nothing listening")
	}
	if d := time.Since(began); d > sendTimeout+time.Second {
		t.Errorf("took %v", d)
	}
}

package report_test

import (
	"slices"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/report"
)

func sameRuns(t *testing.T, got, want []report.RunLine) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("runs:\n got %+v\nwant %+v", got, want)
	}
}

func summary(s string) map[string]string { return map[string]string{"summary": s} }

func TestRunsNewestLast(t *testing.T) {
	s := newStory(t, "build", "")
	s.end(s.launch("coder", nil), "timeout", 61000, nil, summary("half done"))
	s.end(s.launch("coder", nil), "needs_human", 2000, nil, summary("which port?"))
	s.enter("ship", "")
	s.end(s.launch("shipper", nil), "done", 3000, nil, summary("shipped"))
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{
		{Step: "build", Attempt: 1, Outcome: "timeout", Duration: 61000, Summary: "half done"},
		{Step: "build", Attempt: 2, Outcome: "needs_human", Duration: 2000, Summary: "which port?"},
		{Step: "ship", Attempt: 1, Outcome: "done", Duration: 3000, Summary: "shipped"},
	})
}

func TestRunsEmpty(t *testing.T) {
	s := newStory(t, "build", "")
	s.event(ana, event.Taken, nil, event.TakenData{Scope: "card"}, nil)
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{})
}

func TestRunsSummaryFirstLine(t *testing.T) {
	for in, want := range map[string]string{"": "", "\n\nfirst\nsecond": "first", "first\r\nsecond": "first"} {
		s := newStory(t, "build", "")
		s.end(s.launch("coder", nil), "done", 1000, nil, summary(in))
		got := report.Runs(s.h, "")
		if len(got) != 1 || got[0].Summary != want {
			t.Errorf("summary %q: got %+v, want %q", in, got, want)
		}
	}
}

func TestRunsUnfinished(t *testing.T) {
	s := newStory(t, "build", "")
	run := s.launch("coder", nil)
	running := []report.RunLine{{Step: "build", Attempt: 1, Outcome: "running"}}
	sameRuns(t, report.Runs(s.h, *run), running)
	s.event(engineActor, event.Interrupted, run, event.InterruptedData{Reason: "reboot"}, nil)
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{{Step: "build", Attempt: 1, Outcome: "interrupted"}})
	s.event(engineActor, event.RunEnded, run, event.RunEndedData{Outcome: "failed", Attempt: 1, DurationMs: 5000}, nil)
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{{Step: "build", Attempt: 1, Outcome: "failed", Duration: 5000}})
}

func TestRunsSkipsRefusedClaim(t *testing.T) {
	s := newStory(t, "build", "")
	run := s.launch("coder", nil)
	second := s.log.IDs.New(s.card().Head)
	s.event(engineActor, event.Claimed, &second, event.ClaimedData{Slot: "nope", Agent: "coder", Attempt: 2}, nil)
	sameRuns(t, report.Runs(s.h, *run), []report.RunLine{{Step: "build", Attempt: 1, Outcome: "running"}})
}

func TestRunsOrphanFromEarlierVisit(t *testing.T) {
	s := newStory(t, "build", "")
	run := s.launch("coder", nil)
	s.event(ana, event.Moved, nil, event.MovedData{From: "build", To: "ship"}, nil)
	s.step = "ship"
	if got := s.card().Step; got != "ship" {
		t.Fatalf("the move did not fold: step %s", got)
	}
	s.event(engineActor, event.RunEnded, run, event.RunEndedData{Outcome: "superseded", Attempt: 1, DurationMs: 4000}, nil)
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{{Step: "build", Attempt: 1, Outcome: "superseded", Duration: 4000}})
}

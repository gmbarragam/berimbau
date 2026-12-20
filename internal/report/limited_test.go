package report_test

import (
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/report"
)

func TestLimitedRunIsAnEndedRunThatCounts(t *testing.T) {
	s := newStory(t, "build", "")
	run := s.launch("coder", nil)
	s.event(engineActor, event.RunLimited, run, event.RunEndedData{Outcome: event.OutcomeLimited, Attempt: 1, DurationMs: 5000,
		Models: []event.Usage{{Model: "m", TokensIn: 7}}}, summary("usage limit reached"))
	sameRuns(t, report.Runs(s.h, ""), []report.RunLine{
		{Step: "build", Attempt: 1, Outcome: "limited", Duration: 5000, Summary: "usage limit reached"},
	})
	if got := report.Build(s.h).Total.TokensIn; got != 7 {
		t.Fatalf("total tokens in %d, want 7", got)
	}
}

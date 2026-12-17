package report

import (
	"strings"

	"berimbau/internal/eventlog"
)

// RunLine is one run of a card as `card` lists it.
type RunLine struct {
	Step     string `json:"step"`
	Attempt  int    `json:"attempt"`
	Outcome  string `json:"outcome"`
	Duration int64  `json:"duration_ms"`
	Summary  string `json:"summary"` // first line of run_ended's text "summary", "" when none
}

// Runs lists h's runs in claim order, the newest last; active is the id of the card's
// active run, or "". A run with no end that is neither active nor interrupted is left
// out: its claim was refused or it never started.
func Runs(h eventlog.History, active string) []RunLine {
	lines := []RunLine{}
	for _, v := range Build(h).Visits {
		for _, run := range v.Runs {
			line := RunLine{Step: v.Step, Attempt: run.Attempt}
			switch {
			case run.Ended != nil:
				line.Outcome, line.Duration = run.Ended.Outcome, run.Ended.DurationMs
				first, _, _ := strings.Cut(strings.TrimSpace(run.Text["summary"]), "\n")
				line.Summary = strings.TrimSpace(first)
			case active != "" && run.ID == active:
				line.Outcome = "running"
			case run.Interrupted:
				line.Outcome = "interrupted"
			default:
				continue
			}
			lines = append(lines, line)
		}
	}
	return lines
}

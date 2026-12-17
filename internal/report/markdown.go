package report

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/stamp"
)

const none = "(none)"

// Markdown renders the report. Free text goes verbatim inside a fence one backtick
// longer than its longest backtick run; times are RFC 3339 UTC as stored.
func (r Report) Markdown() []byte {
	return []byte(r.render(cut{}).String())
}

// render writes the report at cut level c.
func (r Report) render(c cut) *writer {
	w := &writer{cut: c}
	if c.reduce {
		w.olderRuns, w.olderRounds, w.olderVisits = r.older()
	}
	w.f("# Report · card %s\n\n", cmp.Or(r.Card, none))
	w.f("- status: %s\n- step: %s\n- owner: %s\n\n", cmp.Or(r.Status, none), cmp.Or(r.Step, none), cmp.Or(r.Owner, none))
	if l := r.Landed; l != nil {
		w.f("- ended by a landed check: %s\n\n", l)
	}
	w.header = w.Len()

	w.f("## 1. Request\n\n")
	if c := r.Created; c != nil {
		w.f("- by %s at %s\n\n", who(*c), stampText(c.TS))
		w.text("Title", c.Text["title"])
		w.text("Body", c.Text["body"])
	} else {
		w.f("%s\n\n", none)
	}

	w.f("## 2. Plan\n\n")
	w.text("Task", r.task())
	w.runs(r.visits(RolePlan), w.brief)

	w.f("## 3. Execution\n\n")
	w.runs(r.visits(RoleExecution), w.full)

	w.f("## 4. Review rounds\n\n")
	if len(r.Rounds) == 0 {
		w.f("%s\n\n", none)
	}
	for _, rd := range r.Rounds {
		w.f("### Round %d · step %s · check %s\n\n", rd.N, rd.Step, rd.Check.Check)
		w.f("- %s\n\n", checkLine(rd.Check))
		older := w.olderRounds[rd]
		if older {
			w.roundsReduced++
		} else {
			w.output("Findings", rd.Check.Output)
		}
		switch {
		case rd.Fix == nil:
			w.f("- fix: %s\n\n", none)
		case older:
			w.f("- fix: run %s\n\n", rd.Fix.ID)
		default:
			w.f("- fix: run %s · %s\n\n", rd.Fix.ID, outcome(rd.Fix))
			w.text("Fix summary", rd.Fix.Text["summary"])
			w.text("Fix changes", rd.Fix.Text["changes"])
		}
		w.f("- ended: %s\n\n", rd.End)
		if d := rd.Human; d != nil {
			w.f("- then: %s\n\n", d.line())
			if d.Label != "" && !older {
				w.text(title(d.Label), d.Text)
			}
		}
	}

	w.f("## 5. Validation evidence\n\n")
	vs := r.visits(RoleValidation)
	if len(vs) == 0 {
		w.f("%s\n\n", none)
	}
	for _, v := range vs {
		w.f("### Visit %s · step %s\n\n", v.Epoch, v.Step)
		if len(v.Checks) == 0 {
			w.f("- checks: %s\n\n", none)
		}
		if w.olderVisits[v] {
			w.visitsReduced++
			w.checkLines(v.Checks)
		} else {
			w.checks(v.Checks)
		}
		for _, run := range v.Runs {
			w.run(run, w.brief)
		}
	}

	w.f("## 6. Human decisions\n\n")
	if len(r.Decisions) == 0 {
		w.f("%s\n\n", none)
	}
	for _, d := range r.Decisions {
		w.f("- %s\n\n", d.line())
		if d.Label != "" {
			w.text(title(d.Label), d.Text)
		}
	}

	w.f("## Totals and notes\n\n")
	w.f("| model | cost | tokens in | tokens out | cache read | cache write |\n|---|---|---|---|---|---|\n")
	for _, t := range r.Totals {
		w.usageRow(model(t), t)
	}
	w.usageRow("total", r.Total)
	w.f("\n")
	w.list("Skipped pages", len(r.Skipped), func(i int) string { return r.Skipped[i].Path + ": " + r.Skipped[i].Why })
	w.list("Fold warnings", len(r.Warnings), func(i int) string { return r.Warnings[i] })
	w.f("as of %s\n", cmp.Or(r.AsOf, none))
	return w
}

// task is the plan's task: the last non-empty card text a plan run handed in done.
func (r Report) task() string {
	task := ""
	for _, v := range r.visits(RolePlan) {
		for _, run := range v.Runs {
			if run.Ended != nil && run.Ended.Outcome == "done" && run.Text["card"] != "" {
				task = run.Text["card"]
			}
		}
	}
	return task
}

func (r Report) visits(role string) []*Visit {
	var vs []*Visit
	for _, v := range r.Visits {
		if v.Role == role {
			vs = append(vs, v)
		}
	}
	return vs
}

func (d Decision) line() string {
	who := d.Who
	if d.AnsweredBy != "" {
		who += ", answered by " + codeSpan(d.AnsweredBy) + " (claimed)"
	}
	return fmt.Sprintf("%s · %s · step %s · by %s · %s", stampText(d.At), d.Kind, cmp.Or(d.Step, none), who, cmp.Or(d.What, none))
}

// codeSpan puts one line of a caller's words where markdown, HTML and @mentions are
// not read. A page another writer made may hold a newline, which would end the span.
func codeSpan(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	tick := strings.Repeat("`", longestRun(s, '`')+1)
	if strings.HasPrefix(s, "`") || strings.HasSuffix(s, "`") {
		s = " " + s + " "
	}
	return tick + s + tick
}

type writer struct {
	strings.Builder
	cut         cut
	header      int // bytes before the first section: where a cut report's notice goes
	olderRuns   map[*Run]bool
	olderRounds map[*Round]bool
	olderVisits map[*Visit]bool

	outputs, texts, runsReduced, roundsReduced, visitsReduced int // what the cut took
}

func (w *writer) f(format string, args ...any) { fmt.Fprintf(w, format, args...) }

// text writes a labelled free text, or (none).
func (w *writer) text(label, s string) { w.fenced(label, s, w.cut.text, &w.texts) }

// output is text for a check's output, which has its own limit.
func (w *writer) output(label, s string) { w.fenced(label, s, w.cut.output, &w.outputs) }

// fenced writes s verbatim unless the cut level shortens it, which shortened counts.
func (w *writer) fenced(label, s string, limit int, shortened *int) {
	if w.cut != (cut{}) {
		s = strings.ToValidUTF8(s, "�") // a cut report is valid UTF-8 whatever a check printed
	}
	if m := middle(s, limit); m != s {
		s = m
		*shortened++
	}
	if s == "" {
		w.f("%s: %s\n\n", label, none)
		return
	}
	fence := strings.Repeat("`", max(3, longestRun(s, '`')+1))
	w.f("%s:\n\n%stext\n%s\n%s\n\n", label, fence, s, fence)
}

func (w *writer) runs(vs []*Visit, each func(*Run)) {
	n := 0
	for _, v := range vs {
		for _, run := range v.Runs {
			w.f("### Run %s · step %s · attempt %d\n\n", run.ID, v.Step, run.Attempt)
			w.run(run, each)
			n++
		}
		var alone []Check
		for _, ck := range v.Checks {
			if ck.ForRun == "" {
				alone = append(alone, ck)
			}
		}
		if len(alone) > 0 {
			w.f("### Checks · step %s · visit %s\n\n", v.Step, v.Epoch)
			w.checks(alone)
			n++
		}
	}
	if n == 0 {
		w.f("%s\n\n", none)
	}
}

// run writes a run with each, or in one line when the cut level reduces it.
func (w *writer) run(run *Run, each func(*Run)) {
	if !w.olderRuns[run] {
		each(run)
		return
	}
	w.runsReduced++
	w.f("- %s · %s\n\n", cmp.Or(run.Agent, none), outcome(run))
}

// brief is a plan or validation run: agent, outcome, summary, decisions.
func (w *writer) brief(run *Run) {
	w.f("- agent: %s\n- outcome: %s\n\n", cmp.Or(run.Agent, none), outcome(run))
	w.text("Summary", run.Text["summary"])
	w.text("Decisions", run.Text["decisions"])
}

// full is an execution run with its usage, checks and every text.
func (w *writer) full(run *Run) {
	sha := none
	if run.SHA != "" {
		sha = run.SHA[:min(12, len(run.SHA))]
	}
	w.f("- agent: %s (sha %s)\n- outcome: %s\n", cmp.Or(run.Agent, none), sha, outcome(run))
	if e := run.Ended; e != nil {
		w.f("- started: %s · duration %s\n", stampText(e.StartedAt), Duration(e.DurationMs))
		for _, u := range rows(e) {
			w.f("- model %s: %s\n", model(u), usage(u))
		}
	}
	for _, l := range run.Lines {
		w.f("- %s\n", l)
	}
	for _, ck := range run.Checks {
		w.f("- %s\n", checkLine(ck))
	}
	w.f("\n")
	w.text("Changes", run.Text["changes"])
	w.text("Summary", run.Text["summary"])
	w.text("Decisions", run.Text["decisions"])
}

// checks lists check results, then the output of each that did not pass.
func (w *writer) checks(cks []Check) {
	w.checkLines(cks)
	for _, ck := range cks {
		if ck.Outcome != "pass" {
			w.output("Output of "+ck.Check+" ("+ck.ID+")", ck.Output)
		}
	}
}

func (w *writer) checkLines(cks []Check) {
	for _, ck := range cks {
		w.f("- %s\n", checkLine(ck))
	}
	w.f("\n")
}

func (w *writer) usageRow(name string, u event.Usage) {
	w.f("| %s | %.4f | %d | %d | %d | %d |\n", name, u.Cost, u.TokensIn, u.TokensOut, u.CacheRead, u.CacheWrite)
}

func (w *writer) list(label string, n int, item func(int) string) {
	if n == 0 {
		w.f("%s: %s\n\n", label, none)
		return
	}
	w.f("%s:\n\n", label)
	for i := range n {
		w.f("- %s\n", item(i))
	}
	w.f("\n")
}

func outcome(run *Run) string {
	e := run.Ended
	if e == nil {
		return none
	}
	s := fmt.Sprintf("%s (exit %d", e.Outcome, e.ExitCode)
	if e.Signal != "" {
		s += ", signal " + e.Signal
	}
	return s + ")"
}

// checkLine is a check's result and what each model it called cost.
func checkLine(ck Check) string {
	s := fmt.Sprintf("check %s: %s (code %d, %s)", ck.Check, ck.Outcome, ck.Code, Duration(ck.Ms))
	for _, u := range ck.Models {
		s += fmt.Sprintf(" · model %s: $%.4f", cmp.Or(u.Model, none), u.Cost)
	}
	return s
}

// model names u's row: its model, and its role when it is not the agent's own.
func model(u event.Usage) string {
	if u.Role != "" {
		return cmp.Or(u.Model, none) + " (" + u.Role + ")"
	}
	return cmp.Or(u.Model, none)
}

func usage(u event.Usage) string {
	return fmt.Sprintf("$%.4f · tokens in %d · out %d · cache read %d · cache write %d",
		u.Cost, u.TokensIn, u.TokensOut, u.CacheRead, u.CacheWrite)
}

// Duration writes ms as 1h02m03s, 2m03s or 3s, rounded down to the second.
func Duration(ms int64) string {
	s := ms / 1000
	h, m := s/3600, s%3600/60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh%02dm%02ds", h, m, s%60)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s%60)
	}
	return fmt.Sprintf("%ds", s)
}

func stampText(t stamp.Wall) string {
	if t.IsZero() {
		return none
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func title(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

func longestRun(s string, c rune) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == c {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

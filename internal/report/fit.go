package report

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// GitHubBodyMax is the largest pull request body GitHub takes. Source: `gh pr create`
// answers `Body is too long (maximum is 65536 characters)`, seen on card 01m9t866,
// 2026-12-14. Fit counts bytes: a text never has more characters than bytes, so the
// bound holds however GitHub counts.
const GitHubBodyMax = 65536

// cut is how much a rendering leaves out. The zero value is the full report.
type cut struct {
	output int  // byte limit of a check output; 0 is whole
	text   int  // byte limit of any other free text; 0 is whole
	reduce bool // earlier runs, rounds and validation visits take one line
}

// cuts are the levels Fit tries, in order.
var cuts = []cut{
	{output: 4000},
	{output: 4000, reduce: true},
	{output: 1000, text: 4000, reduce: true},
	{output: 300, text: 500, reduce: true},
}

const cutEnd = "\n[... the rest of the report is cut ...]\n"

// Fit is Markdown in at most limit bytes. A report that fits is returned as it is;
// otherwise it is cut as little as the levels allow and says so.
func (r Report) Fit(limit int) []byte {
	whole := r.Markdown()
	if len(whole) <= limit {
		return whole
	}
	var w *writer
	for _, c := range cuts {
		w = r.render(c)
		what := fmt.Sprintf(". Shortened: %d check outputs and %d other texts. Reduced to one line: %d runs, %d rounds and %d validation visits.",
			w.outputs, w.texts, w.runsReduced, w.roundsReduced, w.visitsReduced)
		if out := w.noticed(r.Card, limit, what); len(out) <= limit {
			return []byte(out)
		}
	}
	return endCut(w.noticed(r.Card, limit, ": the end was cut."), limit)
}

// noticed is the rendering with the notice of a cut report under its header.
func (w *writer) noticed(card string, limit int, what string) string {
	s := w.String()
	return fmt.Sprintf("%s> Cut to fit %d bytes%s\n> All of it: `berimbau report %s`\n\n%s",
		s[:w.header], limit, what, card, s[w.header:])
}

// endCut keeps the whole lines of s that fit in limit bytes together with the close
// of a fence left open and the cut marker.
func endCut(s string, limit int) []byte {
	if limit < len(cutEnd) {
		return []byte(cutEnd[:max(0, limit)])
	}
	end, open := 0, ""
	for line := range strings.Lines(s) {
		next := open
		switch bare := strings.TrimSuffix(line, "\n"); {
		case open == "" && strings.HasPrefix(bare, "```"):
			next = strings.TrimSuffix(bare, "text")
		case bare == open:
			next = ""
		}
		need := end + len(line) + len(cutEnd)
		if next != "" {
			need += len(next) + 1
		}
		if need > limit {
			break
		}
		end, open = end+len(line), next
	}
	out := s[:end]
	if open != "" {
		out += open + "\n"
	}
	return []byte(out + cutEnd)
}

// middle keeps the head and the tail of s, limit bytes in all, around a line that
// says how much is gone: review findings start at the top, test failures end at the
// bottom. It returns s when that would not be shorter.
func middle(s string, limit int) string {
	if limit == 0 || len(s) <= limit {
		return s
	}
	head, tail := limit/2, len(s)-(limit-limit/2)
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	out := fmt.Sprintf("%s\n[... %d bytes cut ...]\n%s", s[:head], tail-head, s[tail:])
	if len(out) >= len(s) {
		return s
	}
	return out
}

// older are the runs, rounds and validation visits that are not the last of their step.
func (r Report) older() (runs map[*Run]bool, rounds map[*Round]bool, visits map[*Visit]bool) {
	runs, rounds, visits = map[*Run]bool{}, map[*Round]bool{}, map[*Visit]bool{}
	lastRun, lastRound, lastVisit := map[string]*Run{}, map[string]*Round{}, map[string]*Visit{}
	for _, v := range r.Visits {
		for _, run := range v.Runs {
			if p := lastRun[v.Step]; p != nil {
				runs[p] = true
			}
			lastRun[v.Step] = run
		}
		if v.Role == RoleValidation {
			if p := lastVisit[v.Step]; p != nil {
				visits[p] = true
			}
			lastVisit[v.Step] = v
		}
	}
	for _, rd := range r.Rounds {
		if p := lastRound[rd.Step]; p != nil {
			rounds[p] = true
		}
		lastRound[rd.Step] = rd
	}
	return runs, rounds, visits
}

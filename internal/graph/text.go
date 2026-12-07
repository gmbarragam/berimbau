package graph

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/state"
)

// width is the longest line of Text, in runes.
const width = 80

// Clip makes agent output safe for one line: no control characters (tabs and escape
// codes included) and at most max runes, the last one "…" when cut. max is at least 1.
func Clip(s string, max int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// ansi is a terminal control sequence, whole: Clip alone would leave its tail.
var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

// chain lays items out in lines of at most width runes, wrapping between them.
type chain struct {
	lines        []string
	first        string // what starts the first line
	between      string // what separates two items of a line
	wrap         string // what starts a following line
	atLine, atCo int    // where the current item landed; atLine -1 when it is not here
}

func (c *chain) add(item string, current bool) {
	n := utf8.RuneCountInString
	var col int
	switch last := len(c.lines) - 1; {
	case last < 0:
		col = n(c.first)
		c.lines = append(c.lines, c.first+item)
	case n(c.lines[last])+n(c.between)+n(item) <= width:
		col = n(c.lines[last]) + n(c.between)
		c.lines[last] += c.between + item
	default:
		col = n(c.wrap)
		c.lines = append(c.lines, c.wrap+item)
	}
	if current {
		c.atLine, c.atCo = len(c.lines)-1, col
	}
}

// Text is the board's chain of steps for a terminal, with t's marks and, under the
// card's step, why it is there and what comes next. No line exceeds 80 runes.
func Text(b *board.Board, t *Trail) []byte {
	mark := func(id string) (string, bool) {
		switch {
		case t == nil:
			return "", false
		case id == t.Card.Step && t.Card.Status != state.Done:
			return " ●", true
		case t.Passed[id]:
			return " ✓", false
		}
		return "", false
	}
	main := &chain{between: " ─▸ ", wrap: "─▸ ", atLine: -1}
	also := &chain{first: "also: ", between: " · ", wrap: "      ", atLine: -1}
	add := func(c *chain, id string) {
		m, current := mark(id)
		c.add(id+m, current)
	}

	seen := map[string]bool{}
	end := false
	for i := 0; i < len(b.Steps); {
		s := b.Steps[i]
		seen[s.ID] = true
		add(main, s.ID)
		if s.Next == "" {
			end = true
			break
		}
		if seen[s.Next] {
			break
		}
		i = slices.IndexFunc(b.Steps, func(x board.Step) bool { return x.ID == s.Next })
		if i < 0 {
			break
		}
	}
	if end {
		if t != nil && t.Card.Status == state.Done {
			main.add("done ●", true)
		} else {
			main.add("done", false)
		}
	}
	for _, s := range b.Steps {
		if !seen[s.ID] {
			add(also, s.ID)
		}
	}

	if t != nil {
		switch {
		case main.atLine >= 0:
			main.under(details(b, t, main.atCo))
		case also.atLine >= 0:
			also.under(details(b, t, also.atCo))
		}
	}
	out := append(main.lines, also.lines...)
	if t != nil {
		// The card's step is not on the board: the details go under the chain.
		if main.atLine < 0 && also.atLine < 0 {
			out = append(out, details(b, t, 0)...)
		}
		onBoard := map[Move]bool{}
		for _, e := range engine.Transitions(b) {
			onBoard[Move{e.From, e.To, e.On}] = true
		}
		for _, m := range missing(t, onBoard) {
			out = append(out, Clip(m, width))
		}
	}
	return []byte(strings.Join(out, "\n") + "\n")
}

// under puts lines right below the line that holds the current item.
func (c *chain) under(lines []string) {
	c.lines = slices.Insert(c.lines, c.atLine+1, lines...)
}

// details are the lines under the card's step, indented to col or less, so they fit.
func details(b *board.Board, t *Trail, col int) []string {
	c := t.Card
	st, known := b.Step(c.Step)
	n := utf8.RuneCountInString

	// The retry line is why; its quote is the part that is cut to fit.
	retry, quote := "", ""
	if c.Feedback != nil || c.Attempts > 0 {
		switch {
		case c.Feedback == nil:
			retry = "↺ run ✗"
		case c.Feedback.Source == "reject":
			retry = "↺ rejected"
		default:
			retry = "↺ " + strings.TrimPrefix(c.Feedback.Source, "check:") + " ✗"
		}
		if known && retry != "↺ rejected" {
			retry += fmt.Sprintf(" %d/%d", c.Attempts, b.Limits(c.Step).MaxAttempts)
		}
		if c.Feedback != nil {
			first, _, _ := strings.Cut(strings.TrimSpace(c.Feedback.Text), "\n")
			quote = Clip(ansi.ReplaceAllString(first, ""), width)
		}
	}

	var rest []string
	switch c.Status {
	case state.AwaitingHuman, state.Failed, state.Stopped, state.Interrupted, state.Cancelled:
		line := "● " + string(c.Status)
		if c.Reason != "" {
			line += ": " + c.Reason
		}
		rest = append(rest, line)
	}
	if known && c.Status != state.Done && c.Status != state.Cancelled {
		who := "waits for you"
		if b.Limits(c.Step).OnExhausted == "failed" {
			who = "failed"
		}
		line := "✗ exhausted → " + who
		if len(st.Agents) > 0 {
			line += " → reject goes back to " + c.Step
		} else {
			// `reject` has no default on a checks-only step.
			for _, id := range slices.Backward(c.Visited) {
				if s, ok := b.Step(id); ok && len(s.Agents) > 0 {
					line += " → reject --to " + id
					break
				}
			}
		}
		rest = append(rest, line)
	}

	indent := col
	for _, l := range rest {
		indent = min(indent, width-n(l))
	}
	if retry != "" {
		// Keep room for some of the quote.
		need := n(retry)
		if quote != "" {
			need += min(n(quote), 24) + 4
		}
		indent = min(indent, width-need)
	}
	indent = max(indent, 0)

	var out []string
	pad := strings.Repeat(" ", indent)
	if retry != "" {
		line := retry
		if quote != "" {
			if room := width - indent - n(retry) - 4; room > 0 {
				line += `: "` + Clip(quote, room) + `"`
			}
		}
		out = append(out, pad+Clip(line, width-indent))
	}
	for _, l := range rest {
		out = append(out, pad+Clip(l, width-indent))
	}
	return out
}

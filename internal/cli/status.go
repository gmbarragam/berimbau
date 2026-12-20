package cli

import (
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"berimbau/internal/engine"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// statusOpts is how status prints: all and closed list every finished card too, done the
// ones of the last doneWindow; mine says the cards are only this checkout's, so the hidden
// line's command keeps --mine; width cuts lines to a terminal's columns, 0 cuts nothing.
type statusOpts struct {
	all, done, closed, mine bool
	width                   int
	color                   bool
}

const (
	doneWindow = 24 * time.Hour // the finished cards --done lists
	underCard  = "      "       // the indent of the lines under a card
	minCut     = 10             // the fewest runes a cut title or line keeps

	yellow = "\x1b[33m"
	red    = "\x1b[31m"
	reset  = "\x1b[0m"
)

// reasonWords says a card's reason code in plain words; a code it lacks prints as itself.
var reasonWords = map[string]string{
	engine.ReasonAttemptsExhausted:  "used all its attempts",
	engine.ReasonResumesExhausted:   "used all its resumes",
	engine.ReasonNoAgentMatched:     "no agent of the step matches",
	engine.ReasonGate:               "waits for your approval",
	engine.ReasonBoardChanged:       "the board changed under it",
	engine.ReasonWorkspaceFailed:    "its workspace could not be prepared",
	engine.ReasonRunFileRefused:     "a file of its run directory was not a regular file",
	engine.ReasonTooHeavy:           "weighs more than this checkout's wip",
	engine.ReasonNotYetRepeated:     "said not_yet 3 times with no new commit",
	state.ReasonLogTampered:         "a page of its log cannot be read",
	state.ReasonAgentNeedsHuman:     "the agent asks for you",
	"enter_check_fail":              "an enter check failed",
	"enter_check_needs_human":       "an enter check needs you",
	"when_check_needs_human":        "a when check needs you",
	state.ReasonExitCheckNeedsHuman: "an exit check needs you",
}

// statusGroups are the headers of status, in the order they print.
var statusGroups = []struct {
	header   string
	statuses []state.Status
}{
	{"waits for you", []state.Status{state.AwaitingHuman}},
	{"running", []state.Status{state.Running}},
	{"queued", []state.Status{state.Idle, state.Interrupted}},
	{"stopped or failed", []state.Status{state.Stopped, state.Failed}},
	{"done", []state.Status{state.Done}},
	{"cancelled", []state.Status{state.Cancelled}},
}

// showStatus is how a command prints out: status depends on its flags and on the
// terminal, card's text on the terminal's width; everything else is render's.
func showStatus(w io.Writer, out any, a call) error {
	if v, ok := out.(engine.View); ok && !a.json {
		if f, ok := w.(*os.File); ok && isTerminal(f) {
			return cardText(w, v, windowSize(f).cols)
		}
	}
	o, ok := out.(engine.Overview)
	if !ok || a.json {
		return render(w, out, a.json)
	}
	opts := statusOpts{all: a.all, done: a.done, closed: a.closed, mine: a.mine}
	if f, ok := w.(*os.File); ok && isTerminal(f) {
		opts.width = windowSize(f).cols
		_, noColor := os.LookupEnv("NO_COLOR")
		opts.color = !noColor
	}
	return renderStatus(w, o, opts)
}

// renderStatus prints the summary line, the listed cards by what they need, newest
// activity first, the count of the finished cards it hides and the hold about the
// checkout, once. It reads only its arguments.
func renderStatus(w io.Writer, o engine.Overview, opts statusOpts) error {
	var listed []engine.View
	count := map[state.Status]int{}
	hidden := map[state.Status]int{}
	for _, v := range o.Cards {
		c := v.Card
		count[c.Status]++
		if (c.Status == state.Done || c.Status == state.Cancelled) && !opts.all && !opts.closed &&
			!(opts.done && stateAge(o.Now, c.Since.At) <= doneWindow) {
			hidden[c.Status]++
			continue
		}
		listed = append(listed, v)
	}
	// Head is an event id, so it orders by activity; stored stamps do not.
	slices.SortStableFunc(listed, func(a, b engine.View) int { return strings.Compare(b.Card.Head, a.Card.Head) })

	var b strings.Builder
	b.WriteString(summaryLine(o, count) + "\n")
	if o.Paused {
		b.WriteString(pausedLine + "\n")
	}
	if f := o.FlowBehind; f != nil {
		b.WriteString(f.Line() + "\n")
	}
	if f := o.FetchFailed; f != nil {
		worked := "none has worked yet"
		if !f.Worked.IsZero() {
			worked = "last one worked " + ageText(stateAge(o.Now, f.Worked)) + " ago"
		}
		fmt.Fprintf(&b, "fetch of %s fails; %s\n", f.Upstream, worked)
	}

	var wShort, wStep, wAge, wRepo int
	for _, v := range listed {
		wRepo = max(wRepo, utf8.RuneCountInString(v.Repo))
		wShort = max(wShort, utf8.RuneCountInString(v.Short))
		wStep = max(wStep, utf8.RuneCountInString(clipLine(v.Card.Step, maxAgentLine)))
		wAge = max(wAge, len(ageText(stateAge(o.Now, v.Card.Since.At))))
	}
	titleRoom := math.MaxInt
	underRoom := math.MaxInt
	if opts.width > 0 {
		// Two spaces before each of the four columns.
		titleRoom = max(opts.width-wShort-wStep-wAge-8, minCut)
		if wRepo > 0 {
			titleRoom = max(opts.width-wShort-wStep-wAge-wRepo-10, minCut)
		}
		underRoom = max(opts.width-len(underCard), minCut)
	}
	paint := func(color, line string) {
		if opts.color && color != "" {
			line = color + line + reset
		}
		b.WriteString(line + "\n")
	}

	var checkout *engine.Hold
	for _, g := range statusGroups {
		headed := false
		for _, v := range listed {
			c := v.Card
			if !slices.Contains(g.statuses, c.Status) {
				continue
			}
			color := ""
			switch c.Status {
			case state.AwaitingHuman:
				color = yellow
			case state.Failed:
				color = red
			}
			if !headed {
				headed = true
				header := ""
				if c.Status == state.AwaitingHuman {
					header = yellow
				}
				paint(header, g.header)
			}
			row := "  " + pad(v.Short, wShort) + "  " + pad(clipLine(c.Step, maxAgentLine), wStep) + "  " +
				pad(ageText(stateAge(o.Now, c.Since.At)), wAge) + "  "
			if wRepo > 0 {
				row += pad(v.Repo, wRepo) + "  "
			}
			row += clipLine(firstLine(c.Title), titleRoom)
			paint(color, strings.TrimRight(row, " "))
			for _, line := range underLines(v) {
				b.WriteString(underCard + clipLine(line, underRoom) + "\n")
			}
			if h := v.Hold; h != nil && h.AboutCheckout() {
				checkout = h
			}
		}
	}

	if done, cancelled := hidden[state.Done], hidden[state.Cancelled]; done+cancelled > 0 {
		flags := "--closed"
		if opts.mine {
			flags = "--mine --closed"
		}
		fmt.Fprintf(&b, "%s hidden: berimbau status %s\n", finishedCounts(done, cancelled, " and "), flags)
	}
	if checkout != nil {
		fmt.Fprintf(&b, "hold: %s: %s\n", checkout.Reason, checkout.Detail)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// summaryLine counts the cards by what they need, then the capacity of this checkout.
func summaryLine(o engine.Overview, count map[state.Status]int) string {
	parts := []string{clipLine(o.Name, maxAgentLine)}
	if o.Paused {
		parts = append(parts, "paused")
	}
	add := func(n int, words string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, words))
		}
	}
	add(count[state.Running], "running")
	waits := "waits for you"
	if count[state.AwaitingHuman] > 1 {
		waits = "wait for you"
	}
	add(count[state.AwaitingHuman], waits)
	add(count[state.Idle]+count[state.Interrupted], "queued")
	add(count[state.Stopped], "stopped")
	add(count[state.Failed], "failed")
	if s := finishedCounts(count[state.Done], count[state.Cancelled], ", "); s != "" {
		parts = append(parts, s)
	}
	if len(o.Cards) == 0 {
		parts = append(parts, "no cards")
	}
	wip := fmt.Sprintf("wip %d/%d", o.Used, o.WIP)
	if o.Weightless > 0 {
		wip += fmt.Sprintf(", %d at weight 0", o.Weightless)
	}
	return fmt.Sprintf("%s (%s)", strings.Join(parts, " · "), wip)
}

// finishedCounts is "N done<between>M cancelled", either alone when the other is zero.
func finishedCounts(done, cancelled int, between string) string {
	var parts []string
	if done > 0 {
		parts = append(parts, fmt.Sprintf("%d done", done))
	}
	if cancelled > 0 {
		parts = append(parts, fmt.Sprintf("%d cancelled", cancelled))
	}
	return strings.Join(parts, between)
}

// underLines are what status says under a card's row.
func underLines(v engine.View) []string {
	c := v.Card
	var out []string
	switch c.Status {
	case state.AwaitingHuman, state.Stopped, state.Failed:
		if words, ok := reasonWords[c.Reason]; ok {
			out = append(out, words)
		} else if c.Reason != "" {
			out = append(out, c.Reason)
		}
	case state.Interrupted:
		out = append(out, "interrupted: the next tick resumes it")
	}
	if h := v.Hold; h != nil {
		out = append(out, "hold: "+h.Reason)
		if h.Reason == engine.HoldNewerEngine || h.Reason == engine.HoldUsageWait || h.Reason == engine.HoldCannotRun {
			out = append(out, h.Detail)
		}
		if v.NotYours {
			out = append(out, "not yours: take it or assign it")
		}
	}
	if line := progressLine(v.Progress); line != "" {
		out = append(out, line)
	}
	if at := v.ReservedSince; at != nil {
		out = append(out, "waiting for room (reserved since "+at.Local().Format("15:04")+")")
	} else if v.ShortOfRoom {
		out = append(out, "waiting for room")
	}
	return out
}

// stateAge is how long before now the card's state was recorded, to show it.
func stateAge(now, since stamp.Wall) time.Duration {
	return now.WallClock().Sub(since.WallClock())
}

// ageText is d in its largest whole unit of minutes, hours or days; a negative d, from a
// clock behind the one that wrote the record, is 0m.
func ageText(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", max(d, 0)/time.Minute)
}

// pad fills s with spaces to width runes.
func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(width-utf8.RuneCountInString(s), 0))
}

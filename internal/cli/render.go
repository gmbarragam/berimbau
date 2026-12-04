package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

type cardJSON struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Step     string   `json:"step"`
	Status   string   `json:"status"`
	Phase    string   `json:"phase"`
	Reason   string   `json:"reason"`
	Detail   string   `json:"detail"`
	Attempts int      `json:"attempts"`
	Resumes  int      `json:"resumes"`
	Active   *runJSON `json:"active"`
	Warnings []string `json:"warnings"`
}

type runJSON struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Machine string `json:"machine"`
	Attempt int    `json:"attempt"`
}

type cardViewJSON struct {
	cardJSON
	Body    string      `json:"body"`
	Events  []eventJSON `json:"events"`
	Skipped []skipJSON  `json:"skipped"`
}

type eventJSON struct {
	event.Event
	Text     map[string]string `json:"text"`
	Author   string            `json:"author"`
	Tampered bool              `json:"tampered"`
}

type tickJSON struct {
	Busy  bool           `json:"busy"`
	Cards []cardTickJSON `json:"cards"`
}

type cardTickJSON struct {
	Card     string   `json:"card"`
	Acts     []string `json:"acts"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error"`
}

type skipJSON struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

func toJSON(c state.Card) cardJSON {
	j := cardJSON{
		ID: c.ID, Title: c.Title, Step: c.Step, Status: string(c.Status), Phase: string(c.Phase),
		Reason: c.Reason, Detail: c.Detail, Attempts: c.Attempts, Resumes: c.Resumes,
		Warnings: append([]string{}, c.Warnings...),
	}
	if r := c.Active; r != nil {
		j.Active = &runJSON{ID: r.ID, Agent: r.Agent, Machine: r.Machine, Attempt: r.Attempt}
	}
	return j
}

func render(w io.Writer, out any, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(jsonOf(out))
	}
	switch v := out.(type) {
	case state.Card:
		return table(w, []state.Card{v}, false)
	case []state.Card:
		if len(v) == 0 {
			_, err := fmt.Fprintln(w, "no cards")
			return err
		}
		return table(w, v, true)
	case engine.View:
		return cardText(w, v)
	case engine.TickResult:
		return tickText(w, v)
	}
	return fmt.Errorf("cli: nothing renders %T", out)
}

func jsonOf(out any) any {
	switch v := out.(type) {
	case state.Card:
		return toJSON(v)
	case []state.Card:
		cards := make([]cardJSON, len(v))
		for i, c := range v {
			cards[i] = toJSON(c)
		}
		return map[string]any{"cards": cards}
	case engine.View:
		j := cardViewJSON{cardJSON: toJSON(v.Card), Body: v.Card.Body, Events: []eventJSON{}, Skipped: []skipJSON{}}
		for _, r := range v.Records {
			text := r.Text
			if text == nil {
				text = map[string]string{}
			}
			j.Events = append(j.Events, eventJSON{Event: r.Event, Text: text, Author: r.Author, Tampered: r.Tampered})
		}
		for _, s := range v.Skipped {
			j.Skipped = append(j.Skipped, skipJSON{s.Path, s.Why})
		}
		return j
	case engine.TickResult:
		j := tickJSON{Busy: v.Busy, Cards: []cardTickJSON{}}
		for _, c := range v.Cards {
			cj := cardTickJSON{Card: c.Card, Acts: append([]string{}, c.Acts...), Warnings: append([]string{}, c.Warnings...)}
			if c.Err != nil {
				cj.Error = c.Err.Error()
			}
			j.Cards = append(j.Cards, cj)
		}
		return j
	}
	return out
}

// tickText is one line per act and warning; the CLI prints card errors to stderr.
func tickText(w io.Writer, r engine.TickResult) error {
	if r.Busy {
		_, err := fmt.Fprintln(w, "tick already running")
		return err
	}
	var b strings.Builder
	for _, c := range r.Cards {
		for _, a := range c.Acts {
			fmt.Fprintf(&b, "%s  %s\n", c.Card, a)
		}
		for _, s := range c.Warnings {
			fmt.Fprintf(&b, "%s  warning: %s\n", c.Card, s)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func table(w io.Writer, cards []state.Card, header bool) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if header {
		fmt.Fprintln(tw, "ID\tSTEP\tSTATUS\tTITLE")
	}
	for _, c := range cards {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.ID, c.Step, status(c), firstLine(c.Title))
	}
	return tw.Flush()
}

func status(c state.Card) string {
	if c.Reason != "" {
		return fmt.Sprintf("%s (%s)", c.Status, c.Reason)
	}
	return string(c.Status)
}

func cardText(w io.Writer, v engine.View) error {
	c := v.Card
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", c.ID, c.Title)
	fmt.Fprintf(&b, "step %s, %s, phase %s, attempts used %d\n", c.Step, status(c), c.Phase, c.Attempts)
	if c.Detail != "" {
		fmt.Fprintf(&b, "detail: %s\n", c.Detail)
	}
	if r := c.Active; r != nil {
		fmt.Fprintf(&b, "active run %s: agent %s on %s, attempt %d\n", r.ID, r.Agent, r.Machine, r.Attempt)
	}
	if c.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimRight(c.Body, "\n"))
	}
	b.WriteString("\nevents:\n")
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, r := range v.Records {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s %s@%s", r.TS.Local().Format(time.DateTime), r.Kind, r.Step, r.Actor.Kind, r.Actor.ID, r.Actor.Machine)
		if reason := r.Text["reason"]; reason != "" {
			fmt.Fprintf(tw, "\t%s", firstLine(reason))
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	if len(v.Skipped) > 0 {
		b.WriteString("\nskipped pages:\n")
		for _, s := range v.Skipped {
			fmt.Fprintf(&b, "  %s (%s)\n", s.Path, s.Why)
		}
	}
	if len(c.Warnings) > 0 {
		b.WriteString("\nwarnings:\n")
		for _, s := range c.Warnings {
			fmt.Fprintf(&b, "  %s\n", s)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

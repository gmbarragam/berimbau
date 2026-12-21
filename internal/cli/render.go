package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"
	"text/tabwriter"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/graph"
	"berimbau/internal/report"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

type cardJSON struct {
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	Step           string         `json:"step"`
	Status         string         `json:"status"`
	Phase          string         `json:"phase"`
	Reason         string         `json:"reason"`
	Detail         string         `json:"detail"`
	Attempts       int            `json:"attempts"`
	Resumes        int            `json:"resumes"`
	Active         *runJSON       `json:"active"`
	Consent        *consentJSON   `json:"consent"`
	Pin            string         `json:"pin"`
	Owner          string         `json:"owner"`
	EffectiveOwner string         `json:"effective_owner"`
	Approvals      []approvalJSON `json:"approvals"`
	Warnings       []string       `json:"warnings"`
	Key            string         `json:"key,omitempty"`
	// SentBack is there only when the last one names an outside answer.
	SentBack *sentBackJSON `json:"sent_back,omitempty"`
}

type sentBackJSON struct {
	Event      string `json:"event"`
	From       string `json:"from"`
	To         string `json:"to"`
	By         string `json:"by"`
	AnsweredBy string `json:"answered_by"`
}

// jsonVersion is the "v" of the outputs a plugin reads: status and inbox, of one board
// or all. It changes when a field is removed or re-typed, not when one is added.
const jsonVersion = 1

type approvalJSON struct {
	Event          string     `json:"event"`
	Step           string     `json:"step"`
	By             string     `json:"by"`
	Epoch          string     `json:"epoch"`
	At             stamp.Wall `json:"at"`
	Run            *string    `json:"run"`
	FingerprintHex string     `json:"fingerprint_hex"`
	AnsweredBy     string     `json:"answered_by,omitempty"`
}

type consentJSON struct {
	Event    string `json:"event"`
	By       string `json:"by"`
	Machine  string `json:"machine"`
	Checkout string `json:"checkout"`
	Scope    string `json:"scope"`
	Epoch    string `json:"epoch"`
	Auto     bool   `json:"auto,omitempty"`
}

type holdJSON struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

// heldJSON is a card with its hold here and its run's progress.json, as status and
// card show it. Only status knows ReservedSince.
type heldJSON struct {
	cardJSON
	Hold          *holdJSON       `json:"hold"`
	Progress      json.RawMessage `json:"progress"`
	ReservedSince string          `json:"reserved_since,omitempty"`
	Repo          string          `json:"repo,omitempty"` // only on a board with more than one
}

type tookJSON struct {
	cardJSON
	Notes []string `json:"notes"`
}

type updateJSON struct {
	Action      string   `json:"action"`
	FastForward bool     `json:"fast_forward"`
	From        string   `json:"from"`
	To          string   `json:"to"`
	Reason      string   `json:"reason"`
	Diff        string   `json:"diff"`
	MinEngine   string   `json:"min_engine"`
	TooOld      bool     `json:"too_old"`
	Declined    bool     `json:"declined"`
	Event       string   `json:"event"`
	Moved       []string `json:"moved"`
	Pinned      []string `json:"pinned"`
	// Why is by card id, for the pinned ones.
	Why map[string]string `json:"why"`
}

type runJSON struct {
	ID      string `json:"id"`
	Agent   string `json:"agent"`
	Machine string `json:"machine"`
	Attempt int    `json:"attempt"`
}

type cardViewJSON struct {
	heldJSON
	Body    string      `json:"body"`
	Events  []eventJSON `json:"events"`
	Skipped []skipJSON  `json:"skipped"`
	Steers  []steerJSON `json:"steers,omitempty"` // the pending steer messages
	Allowed []grantJSON `json:"allowed,omitempty"`
	// Runs is one entry per run, the newest last.
	Runs []report.RunLine `json:"runs"`
}

type grantJSON struct {
	Path string `json:"path"`
	By   string `json:"by"`
}

type steerJSON struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// steerText says when the agent reads a steer message.
func steerText(r engine.SteerResult) string {
	switch {
	case r.Run == "":
		return "recorded; the next run gets it in its feedback"
	case r.When == "after_tool":
		return "sent to run " + r.Run + ", read after the current tool"
	case r.When == "after_turn":
		return "sent to run " + r.Run + ", read after the current turn"
	}
	return "sent to run " + r.Run + "; the runner does not say it reads it, and if it does not a later run gets it"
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
	Card     string    `json:"card"`
	Acts     []string  `json:"acts"`
	Warnings []string  `json:"warnings"`
	Hold     *holdJSON `json:"hold"`
	Error    string    `json:"error"`
	// AutoTaken is set on the turn that took the card under auto_take.
	AutoTaken bool `json:"auto_taken,omitempty"`
}

type skipJSON struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

func toJSON(c state.Card) cardJSON {
	j := cardJSON{
		ID: c.ID, Title: c.Title, Step: c.Step, Status: string(c.Status), Phase: string(c.Phase),
		Reason: c.Reason, Detail: c.Detail, Attempts: c.Attempts, Resumes: c.Resumes,
		Owner: c.Owner, EffectiveOwner: c.EffectiveOwner(), Approvals: []approvalJSON{},
		Warnings: append([]string{}, c.Warnings...),
	}
	for _, a := range c.Approvals {
		j.Approvals = append(j.Approvals, approvalJSON{a.Event, a.Step, a.By, a.Epoch, a.At, a.Run, a.FingerprintHex, a.AnsweredBy})
	}
	j.Key = c.Key
	if s := c.SentBack; s != nil && s.AnsweredBy != "" {
		j.SentBack = &sentBackJSON{s.Event, s.From, s.To, s.By, s.AnsweredBy}
	}
	if r := c.Active; r != nil {
		j.Active = &runJSON{ID: r.ID, Agent: r.Agent, Machine: r.Machine, Attempt: r.Attempt}
	}
	if k := c.Consent; k != nil {
		j.Consent = &consentJSON{Event: k.Event, By: k.By, Machine: k.Machine, Checkout: k.Checkout, Scope: k.Scope, Epoch: k.Epoch, Auto: k.Auto}
	}
	j.Pin = c.FlowPin
	return j
}

func toHoldJSON(h *engine.Hold) *holdJSON {
	if h == nil {
		return nil
	}
	return &holdJSON{h.Reason, h.Detail}
}

func toHeldJSON(v engine.View) heldJSON {
	j := heldJSON{cardJSON: toJSON(v.Card), Hold: toHoldJSON(v.Hold), Progress: v.Progress}
	j.Repo = v.Repo
	if at := v.ReservedSince; at != nil {
		j.ReservedSince = at.Format(time.RFC3339)
	}
	return j
}

// maxAgentLine is how many runes of a line an agent wrote a table prints.
const maxAgentLine = 120

// clipLine makes agent output safe for a table (graph.Clip).
func clipLine(s string, max int) string { return graph.Clip(s, max) }

// progressLine is the top-level string "line" of a progress.json, clipped; "" when
// there is none.
func progressLine(progress json.RawMessage) string {
	var p struct {
		Line any `json:"line"`
	}
	if json.Unmarshal(progress, &p) != nil {
		return ""
	}
	line, _ := p.Line.(string)
	return clipLine(line, maxAgentLine)
}

func render(w io.Writer, out any, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(jsonOf(out))
	}
	switch v := out.(type) {
	case state.Card:
		return cardLine(w, v)
	case engine.Took:
		if err := cardLine(w, v.Card); err != nil {
			return err
		}
		_, err := io.WriteString(w, lines(v.Notes))
		return err
	case engine.View:
		return cardText(w, v, 0)
	case engine.SteerResult:
		_, err := fmt.Fprintf(w, "%s: %s\n", v.Card.ID, steerText(v))
		return err
	case engine.TickResult:
		return tickText(w, v)
	case engine.UpdateReport:
		_, err := io.WriteString(w, updateText(v))
		return err
	case []engine.InboxItem:
		return inboxTable(w, v)
	case pausedInbox:
		if _, err := fmt.Fprintln(w, pausedLine); err != nil {
			return err
		}
		return inboxTable(w, v)
	case backupResult:
		_, err := io.WriteString(w, v.text())
		return err
	case restoreResult:
		_, err := fmt.Fprintf(w, "restored %d events, %d already there\n%s\n", v.Restored.Restored, v.Already, v.Next)
		return err
	case copyResult:
		_, err := fmt.Fprintf(w, "copied %d pages, %d already there, %d ignored\n%s\n", v.Copied, v.Already, v.Ignored, v.Next)
		return err
	}
	return fmt.Errorf("cli: nothing renders %T", out)
}

func jsonOf(out any) any {
	switch v := out.(type) {
	case state.Card:
		return toJSON(v)
	case engine.Took:
		return tookJSON{toJSON(v.Card), append([]string{}, v.Notes...)}
	case engine.Overview:
		cards := make([]heldJSON, len(v.Cards))
		for i, c := range v.Cards {
			cards[i] = toHeldJSON(c)
		}
		m := map[string]any{"v": jsonVersion, "cards": cards, "used": v.Used, "wip": v.WIP}
		if v.Paused {
			m["paused"] = true
		}
		if v.Weightless > 0 {
			m["weightless"] = v.Weightless
		}
		if v.FlowBehind != nil {
			m["flow_behind"] = v.FlowBehind
		}
		if f := v.FetchFailed; f != nil {
			failed := map[string]any{"upstream": f.Upstream}
			if !f.Worked.IsZero() {
				failed["worked"] = f.Worked
			}
			m["fetch_failed"] = failed
		}
		return m
	case []engine.InboxItem:
		return map[string]any{"v": jsonVersion, "items": v}
	case pausedInbox:
		return map[string]any{"v": jsonVersion, "items": []engine.InboxItem(v), "paused": true}
	case engine.UpdateReport:
		p := v.Plan
		why := map[string]string{}
		maps.Copy(why, v.Why)
		return updateJSON{Action: p.Action, FastForward: p.FastForward, From: p.From, To: p.To, Reason: p.Reason, Diff: v.Diff,
			MinEngine: v.MinEngine, TooOld: v.TooOld, Declined: v.Declined, Event: v.Event,
			Moved: append([]string{}, v.Moved...), Pinned: append([]string{}, v.Pinned...), Why: why}
	case engine.SteerResult:
		return map[string]any{"v": jsonVersion, "card": v.Card.ID, "run": v.Run, "when": v.When}
	case engine.View:
		j := cardViewJSON{heldJSON: toHeldJSON(v), Body: v.Card.Body, Events: []eventJSON{}, Skipped: []skipJSON{}, Runs: runsOf(v)}
		for _, s := range v.Card.Steers {
			j.Steers = append(j.Steers, steerJSON{s.ID, s.Text})
		}
		for _, g := range v.Card.Allowed {
			j.Allowed = append(j.Allowed, grantJSON{g.Path, g.By})
		}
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
			cj := cardTickJSON{Card: c.Card, Acts: append([]string{}, c.Acts...), Warnings: append([]string{}, c.Warnings...),
				Hold: toHoldJSON(c.Hold), AutoTaken: c.AutoTook != nil}
			if c.Err != nil {
				cj.Error = c.Err.Error()
			}
			j.Cards = append(j.Cards, cj)
		}
		return j
	}
	return out
}

// tickText is one line per act, warning and hold; the CLI prints card errors to
// stderr. A hold about the checkout is the same for every card, so it is one line.
func tickText(w io.Writer, r engine.TickResult) error {
	if r.Busy {
		_, err := fmt.Fprintln(w, "tick already running")
		return err
	}
	var b strings.Builder
	shown := map[string]bool{}
	for _, c := range r.Cards {
		if h := c.Hold; h != nil && h.AboutCheckout() && !shown[h.Reason] {
			shown[h.Reason] = true
			fmt.Fprintf(&b, "hold: %s: %s\n", h.Reason, h.Detail)
		}
	}
	for _, c := range r.Cards {
		if a := c.AutoTook; a != nil {
			fmt.Fprintf(&b, "auto-take: took card %s \"%s\" (auto_take = true in config.toml)\n", c.Card, a.Title)
			if a.First {
				fmt.Fprintf(&b, "auto-take: every card taken runs an agent and spends tokens; set auto_take = false in %s to stop (shown once)\n", r.Config)
			}
		}
		for _, a := range c.Acts {
			fmt.Fprintf(&b, "%s  %s\n", c.Card, a)
		}
		for _, s := range c.Warnings {
			fmt.Fprintf(&b, "%s  warning: %s\n", c.Card, s)
		}
		if h := c.Hold; h != nil && !h.AboutCheckout() {
			fmt.Fprintf(&b, "%s  hold: %s: %s\n", c.Card, h.Reason, h.Detail)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// cardLine is the line a command prints about the card it wrote to.
func cardLine(w io.Writer, c state.Card) error {
	_, err := fmt.Fprintf(w, "%s  %s  %s  %s\n", c.ID, c.Step, status(c), firstLine(c.Title))
	return err
}

// inboxTable is one line per item, newest first.
func inboxTable(w io.Writer, items []engine.InboxItem) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "nothing waits for you")
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tCARD\tSTEP\tWHY\tTITLE")
	for _, it := range items {
		why := it.Reason
		if it.Detail != "" {
			detail := firstLine(it.Detail)
			// An agent's question is cut; other details hold commands to copy.
			if it.Reason == state.ReasonAgentNeedsHuman {
				detail = clipLine(detail, maxAgentLine)
			}
			why = strings.TrimPrefix(why+": "+detail, ": ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Kind, it.Card, it.Step, why, firstLine(it.Title))
	}
	return tw.Flush()
}

func updateText(r engine.UpdateReport) string {
	var b strings.Builder
	to := flow.Short(r.Plan.To)
	switch {
	case r.Plan.Action == flow.None:
		fmt.Fprintln(&b, r.Plan.Reason)
	case r.Declined:
		fmt.Fprintln(&b, "declined: nothing changed")
	case r.Plan.Action == flow.Pull:
		fmt.Fprintf(&b, "pulled flow %s, the active one\n", to)
	case r.Plan.Action == flow.Publish:
		fmt.Fprintf(&b, "flow %s is active (%s)\n", to, r.Event)
	}
	if r.TooOld && !r.Declined {
		fmt.Fprintf(&b, "board needs engine ≥ %s: install a newer berimbau: `%s`\n", r.MinEngine, upgradeCommand())
	}
	for _, c := range r.Moved {
		fmt.Fprintf(&b, "card %s continues on flow %s\n", c, to)
	}
	for _, c := range r.Pinned {
		if why := r.Why[c]; why != "" {
			fmt.Fprintf(&b, "card %s stays on its flow: %s\n", c, why)
		} else {
			fmt.Fprintf(&b, "card %s runs on another flow: `berimbau take %s` to continue\n", c, c)
		}
	}
	return b.String()
}

func lines(ss []string) string {
	var b strings.Builder
	for _, s := range ss {
		fmt.Fprintln(&b, s)
	}
	return b.String()
}

func status(c state.Card) string {
	if c.Reason != "" {
		return fmt.Sprintf("%s (%s)", c.Status, c.Reason)
	}
	return string(c.Status)
}

// runsOf is v's runs, from its events alone.
func runsOf(v engine.View) []report.RunLine {
	active := ""
	if r := v.Card.Active; r != nil {
		active = r.ID
	}
	return report.Runs(eventlog.History{Card: v.Card.ID, Records: v.Records}, active)
}

// runsText is one line per run, in columns. A width above 0 is the terminal's: each line
// is cut to it; with 0 only the summary is cut, to maxAgentLine.
func runsText(runs []report.RunLine, width int) string {
	summaryMax := maxAgentLine
	if width > 0 {
		summaryMax = max(width, minCut)
	}
	var table strings.Builder
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	for _, r := range runs {
		took := report.Duration(r.Duration)
		if r.Outcome == "running" || r.Outcome == "interrupted" {
			took = "-"
		}
		fmt.Fprintf(tw, "%s\tattempt %d\t%s\t%s\t%s\n", clipLine(r.Step, maxAgentLine), r.Attempt,
			clipLine(r.Outcome, maxAgentLine), took, clipLine(r.Summary, summaryMax))
	}
	tw.Flush() // a Builder takes every write
	var b strings.Builder
	for line := range strings.Lines(table.String()) {
		line = strings.TrimRight(line, " \n")
		if width > 0 {
			line = clipLine(line, max(width-2, minCut))
		}
		b.WriteString("  " + line + "\n")
	}
	return b.String()
}

// cardText is a card in full. width cuts the runs section to a terminal's columns, 0
// does not.
func cardText(w io.Writer, v engine.View, width int) error {
	c := v.Card
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n", c.ID, c.Title)
	fmt.Fprintf(&b, "step %s, %s, phase %s, attempts used %d\n", c.Step, status(c), c.Phase, c.Attempts)
	if h := v.Hold; h != nil {
		fmt.Fprintf(&b, "hold: %s: %s\n", h.Reason, h.Detail)
	}
	if k := c.Consent; k != nil {
		who := "taken by " + k.By + " on " + k.Machine
		if k.Auto {
			who = "taken automatically by " + k.Machine
		}
		fmt.Fprintf(&b, "%s (checkout %s, scope %s), flow %s\n", who, k.Checkout, k.Scope, flow.Short(c.FlowPin))
	}
	if o := c.EffectiveOwner(); o != "" {
		fmt.Fprintf(&b, "owner: %s decides the gates\n", o)
	}
	for _, a := range c.Approvals {
		fmt.Fprintf(&b, "approved: step %s by %s%s\n", a.Step, a.By, answered(a.AnsweredBy))
	}
	if s := c.SentBack; s != nil && s.AnsweredBy != "" {
		fmt.Fprintf(&b, "sent back: step %s to %s by %s%s\n", s.From, s.To, s.By, answered(s.AnsweredBy))
	}
	if c.Detail != "" {
		fmt.Fprintf(&b, "detail: %s\n", c.Detail)
	}
	if r := c.Active; r != nil {
		fmt.Fprintf(&b, "active run %s: agent %s on %s, attempt %d\n", r.ID, r.Agent, r.Machine, r.Attempt)
		if v.Containment != "" {
			fmt.Fprintf(&b, "containment: %s\n", v.Containment)
		}
	}
	for _, g := range c.Allowed {
		fmt.Fprintf(&b, "allowed: %s (by %s)\n", g.Path, g.By)
	}
	for _, s := range c.Steers {
		fmt.Fprintf(&b, "pending steer: %s\n", firstLine(s.Text))
	}
	if c.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimRight(c.Body, "\n"))
	}
	if runs := runsOf(v); len(runs) > 0 {
		b.WriteString("\nruns:\n" + runsText(runs, width))
	}
	b.WriteString("\nevents:\n")
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, r := range v.Records {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s %s@%s", r.TS.Local().Format(time.DateTime), r.Kind, r.Step, r.Actor.Kind, r.Actor.ID, r.Actor.Machine)
		if reason := cmp.Or(r.Text["reason"], r.Text["message"]); reason != "" {
			fmt.Fprintf(tw, "\t%s", firstLine(reason))
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
	if l := report.LandingOf(v.Records, c.Status); l != nil {
		fmt.Fprintf(&b, "\nended by a landed check: %s\n", l)
	}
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

// answered is the outside name of a decision, marked as the caller's word.
func answered(name string) string {
	if name == "" {
		return ""
	}
	return ", answered by " + clipLine(name, maxAgentLine*2) + " (claimed)"
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

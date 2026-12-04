// Package state folds a card's history into its current state. It is pure and never
// reads the board: anything the board decides is already an event.
package state

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
)

type Status string

const (
	Idle          Status = "idle"
	Running       Status = "running"
	AwaitingHuman Status = "awaiting_human"
	Interrupted   Status = "interrupted"
	Stopped       Status = "stopped"
	Failed        Status = "failed"
	Cancelled     Status = "cancelled"
	Done          Status = "done"
)

type Phase string

const (
	Enter   Phase = "enter"
	Claimed Phase = "claimed"
	Agent   Phase = "agent"
	Exit    Phase = "exit"
	Held    Phase = "held"
	Closed  Phase = "closed"
)

// ReasonLogTampered parks a card whose log holds a page with an unreadable first version.
const ReasonLogTampered = "log_tampered"

type Run struct {
	ID, Agent, Machine, Slot string
	Checkout                 string // the claimant's: the run is acted on only from there
	Entry, Attempt           int
	ResumeOf                 *string
	ClaimedAt                time.Time
	Started                  *event.RunStartedData // nil while only claimed
	Ended                    *event.RunEndedData
	ResumeToken              string // hex-decoded resume_hex of interrupted or run_ended
	ResumeHint               string // text `resume`, shown to people only
}

// Feedback is the latest check output that sends the card back or to a human.
// From is the check_result event id; Source is check:<name>.
type Feedback struct{ From, Source, Text string }

type Card struct {
	ID, Title, Body string
	Step            string
	Status          Status
	Phase           Phase
	Reason, Detail  string
	Head            string // id of the last record; the next event id must be greater
	Epoch           string // id of the event that opened this visit to Step
	Launches        int    // claims accepted in this epoch
	Attempts        int    // attempts used in this epoch
	Resumes         int    // resumes used in the current attempt
	Feedback        *Feedback
	Active          *Run  // the run the card is waiting on
	LastRun         *Run  // last closed run of this epoch
	ExitPassed      []int // exit-check indexes passed for LastRun, or for the epoch in a checks-only step
	Open            []Run // claimed or started and not ended, including orphans of stop, move and cancel
	Warnings        []string

	FlowPin   string
	Owner     string
	Approvals []string
}

func (c Card) NextSlot() string { return fmt.Sprintf("%s-%d", c.Epoch, c.Launches+1) }

// Fold replays h. A record a guard refuses only adds a warning.
func Fold(h eventlog.History) Card {
	c := Card{ID: h.Card}
	for _, r := range h.Records {
		if r.Tampered {
			c.warn("%s %s: the page has more than one version; its first version counts", r.Kind, r.ID)
		}
		if r.Author != "" && r.Actor.Kind == event.ActorHuman && r.Actor.ID != r.Author {
			c.warn("%s %s: actor %s is not the author %s", r.Kind, r.ID, r.Actor.ID, r.Author)
		}
		if why := c.apply(r); why != "" {
			c.warn("ignored %s %s: %s", r.Kind, r.ID, why)
		}
		c.Head = r.ID
	}
	for _, s := range h.Skipped {
		if s.Why == eventlog.TamperedUnrecoverable && c.Phase != Closed {
			c.set(AwaitingHuman, Held)
			c.Reason, c.Detail = ReasonLogTampered, s.Path
		}
	}
	return c
}

// rule applies one kind and returns why it was ignored, or "".
type rule func(c *Card, r eventlog.Record, data any) string

var rules = map[event.Kind]rule{
	event.CardCreated: cardCreated,
	event.StepEntered: func(c *Card, r eventlog.Record, _ any) string { return c.enterStep(r, r.Step) },
	event.Moved:       func(c *Card, r eventlog.Record, d any) string { return c.enterStep(r, d.(*event.MovedData).To) },
	event.Claimed:     claimed,
	event.RunStarted:  started,
	event.Resumed:     started,
	event.Interrupted: interrupted,
	event.RunEnded:    runEnded,
	event.CheckResult: checkResult,
	event.Parked:      parked,
	event.CardDone:    cardDone,
	event.Stopped:     stopped,
	event.Cancelled:   cancelled,
}

func (c *Card) apply(r eventlog.Record) string {
	if r.Kind.Reserved() {
		return ""
	}
	f, ok := rules[r.Kind]
	if !ok {
		return "unknown kind"
	}
	if c.Status == Cancelled && r.Kind != event.RunEnded {
		return "the card is cancelled"
	}
	data, _ := event.NewData(r.Kind)
	if err := json.Unmarshal(r.Data, data); err != nil {
		return "data: " + err.Error()
	}
	return f(c, r, data)
}

func cardCreated(c *Card, r eventlog.Record, d any) string {
	if c.Head != "" {
		return "not the first record"
	}
	c.Title, c.Body, c.FlowPin = r.Text["title"], r.Text["body"], r.Flow
	c.enterStep(r, d.(*event.CardCreatedData).Step)
	return ""
}

func (c *Card) enterStep(r eventlog.Record, step string) string {
	c.Step = step
	c.set(Idle, Enter)
	c.Epoch = r.ID
	c.Launches, c.Attempts, c.Resumes = 0, 0, 0
	c.Feedback, c.ExitPassed, c.LastRun, c.Active, c.Approvals = nil, nil, nil, nil, nil
	return ""
}

func claimed(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.ClaimedData)
	switch {
	case r.Run == nil:
		return "no run"
	case data.Slot != c.NextSlot():
		return fmt.Sprintf("slot %s is not the next slot %s", data.Slot, c.NextSlot())
	case c.Status != Idle && c.Status != Interrupted:
		return "the card is " + string(c.Status)
	}
	run := Run{
		ID: *r.Run, Agent: data.Agent, Machine: r.Actor.Machine, Checkout: r.Actor.Checkout, Slot: data.Slot,
		Entry: data.Entry, Attempt: data.Attempt, ResumeOf: data.ResumeOf, ClaimedAt: r.TS,
	}
	c.set(Running, Claimed)
	c.Launches++
	c.Active = &run
	c.Open = append(c.Open, run)
	return ""
}

func started(c *Card, r eventlog.Record, d any) string {
	if !c.isActive(r.Run) {
		return "not the active run"
	}
	c.set(Running, Agent)
	c.Active.Started = d.(*event.RunStartedData)
	if r.Kind == event.Resumed {
		c.Resumes++
	}
	c.syncOpen()
	return ""
}

func interrupted(c *Card, r eventlog.Record, d any) string {
	if !c.isActive(r.Run) {
		return "not the active run"
	}
	if why := c.closeActive(r, nil, d.(*event.InterruptedData).ResumeHex); why != "" {
		return why
	}
	c.set(Interrupted, Enter)
	return ""
}

func runEnded(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.RunEndedData)
	if !c.isActive(r.Run) {
		if r.Run == nil || !c.closeOpen(*r.Run) {
			return "the run is not open"
		}
		return ""
	}
	if why := c.closeActive(r, data, data.ResumeHex); why != "" {
		return why
	}
	switch data.Outcome {
	case "done":
		c.set(Running, Exit)
		c.ExitPassed = nil
	case "needs_human":
		c.set(AwaitingHuman, Held)
		c.Reason = "agent_needs_human"
	case "failed", "timeout":
		c.useAttempt()
		c.set(Idle, Enter)
		c.Detail = data.Outcome
	case "not_yet":
		c.set(Idle, Enter)
	default:
		c.set(Idle, Enter)
		c.warn("run_ended %s: outcome %q on the active run uses no attempt", r.ID, data.Outcome)
	}
	return ""
}

func checkResult(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.CheckResultData)
	feedback := &Feedback{From: r.ID, Source: "check:" + data.Check, Text: r.Text["output"]}
	if data.Phase == "enter" || data.Phase == "when" {
		if data.Outcome != "fail" && data.Outcome != "needs_human" {
			return fmt.Sprintf("%s check outcome %q is not recorded", data.Phase, data.Outcome)
		}
		if c.Phase != Enter {
			return "the card is not in phase enter"
		}
		c.set(AwaitingHuman, Held)
		c.Reason = data.Phase + "_check_" + data.Outcome
		c.Feedback = feedback
		return ""
	}
	if data.Phase != "exit" {
		return fmt.Sprintf("unknown check phase %q", data.Phase)
	}
	checksOnly := c.Status == Idle && c.Phase == Enter && data.ForRun == nil
	if c.Phase != Exit && !checksOnly {
		return "the card is not in phase exit"
	}
	switch data.Outcome {
	case "pass":
		if !slices.Contains(c.ExitPassed, data.Index) {
			c.ExitPassed = append(c.ExitPassed, data.Index)
		}
	case "fail":
		c.useAttempt()
		c.Feedback = feedback
		c.set(Idle, Enter)
	case "needs_human":
		c.Feedback = feedback
		c.set(AwaitingHuman, Held)
	default:
		return fmt.Sprintf("exit check outcome %q is not recorded", data.Outcome)
	}
	return ""
}

func parked(c *Card, r eventlog.Record, d any) string {
	if c.Phase == Closed {
		return "the card is closed"
	}
	data := d.(*event.ParkedData)
	if s := Status(data.Status); s != AwaitingHuman && s != Failed {
		return fmt.Sprintf("parked status %q is not awaiting_human or failed", data.Status)
	}
	c.set(Status(data.Status), Held)
	c.Reason, c.Detail = data.Reason, r.Text["detail"]
	return ""
}

func cardDone(c *Card, _ eventlog.Record, _ any) string {
	if c.Phase == Closed {
		return "the card is closed"
	}
	c.set(Done, Closed)
	return ""
}

func stopped(c *Card, _ eventlog.Record, _ any) string {
	if c.Phase == Closed {
		return "the card is closed"
	}
	c.set(Stopped, Held)
	c.Active = nil
	return ""
}

func cancelled(c *Card, _ eventlog.Record, _ any) string {
	c.set(Cancelled, Closed)
	c.Active = nil
	return ""
}

// set moves the card to status/phase; Reason and Detail describe the old status, so
// they go.
func (c *Card) set(s Status, p Phase) {
	c.Status, c.Phase, c.Reason, c.Detail = s, p, "", ""
}

func (c *Card) useAttempt() {
	c.Attempts++
	c.Resumes = 0
}

func (c *Card) isActive(run *string) bool {
	return run != nil && c.Active != nil && c.Active.ID == *run
}

// closeActive ends the active run and makes it LastRun.
func (c *Card) closeActive(r eventlog.Record, ended *event.RunEndedData, resumeHex string) string {
	token, err := event.FromHex(resumeHex)
	if err != nil {
		return "resume_hex: " + err.Error()
	}
	run := *c.Active
	run.Ended, run.ResumeToken, run.ResumeHint = ended, token, r.Text["resume"]
	c.closeOpen(run.ID)
	c.Active, c.LastRun = nil, &run
	return ""
}

func (c *Card) closeOpen(id string) bool {
	n := len(c.Open)
	c.Open = slices.DeleteFunc(c.Open, func(o Run) bool { return o.ID == id })
	return len(c.Open) < n
}

func (c *Card) syncOpen() {
	for i := range c.Open {
		if c.Open[i].ID == c.Active.ID {
			c.Open[i] = *c.Active
		}
	}
}

func (c *Card) warn(format string, args ...any) {
	c.Warnings = append(c.Warnings, fmt.Sprintf(format, args...))
}

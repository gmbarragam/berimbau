// Package state folds a card's history into its current state. It is pure and never
// reads the board: anything the board decides is already an event.
package state

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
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

// ReasonGate is the reason of a card parked at its step's human gate.
const ReasonGate = "gate"

type Run struct {
	ID, Agent, Machine, Slot string
	Checkout                 string // the claimant's: the run is acted on only from there
	Entry, Attempt           int
	ResumeOf                 *string
	ClaimedAt                stamp.Wall
	Started                  *event.RunStartedData // nil while only claimed
	Ended                    *event.RunEndedData
	ResumeToken              string   // hex-decoded resume_hex of interrupted or run_ended
	ResumeHint               string   // text `resume`, shown to people only
	Steers                   []string // ids of the steers its claim put in the feedback
}

// Steer is a pending message a person sent to the card's agent.
type Steer struct{ ID, Text string }

// Feedback is the latest check output that sends the card back or to a human.
// From is the check_result event id; Source is check:<name>.
type Feedback struct{ From, Source, Text string }

type Card struct {
	ID, Title, Body string
	Repo            string // the repository card_created named, "" without [repos]
	Creator         string // the actor of the card_created; unlike Owner it decides nothing
	Key             string // the caller's key, "" without one
	SentBack        *SentBack
	Step            string
	Visited         []string // every step this card entered, oldest first; a step entered again repeats
	Status          Status
	Phase           Phase
	Reason, Detail  string
	Head            string // id of the last record; the next event id must be greater
	Epoch           string // id of the event that opened this visit to Step
	Launches        int    // claims accepted in this epoch
	Attempts        int    // attempts used in this epoch
	Resumes         int    // resumes used in the current attempt
	LostResumes     int    // resumes of the current attempt that were lost before they started
	Stalls          int    // consecutive not_yet runs of this visit that left HEAD where it was
	StallSummary    string // first line of the last of those runs' summary
	Limits          int    // run_limited events in a row; over 0 the card may wait for the reset
	Feedback        *Feedback
	Steers          []Steer // pending steered messages, in event order; step changes keep them
	Allowed         []Grant // the files under .berimbau/ a person let its agents edit, by path; done and cancel clear it
	Active          *Run    // the run the card is waiting on
	LastRun         *Run    // last closed run of this epoch
	ExitPassed      []int   // exit-check indexes passed for LastRun (a claim clears it), or for the epoch in a checks-only step
	Open            []Run   // claimed or started and not ended, including orphans of stop, move and cancel
	Warnings        []string
	Since           Stamp  // the record that last changed Status, Phase or Reason
	Burned          int    // claims for a slot that the fold refused in this visit
	Seen            uint64 // the xor of a hash of each record id folded so far: which records this is
	// NewerEvent is the id of the first record of a kind this berimbau does not know, ""
	// when there is none. The fold skipped it and may be wrong, so the engine holds the card.
	NewerEvent string

	Consent      *Consent   // the latest accepted taken
	FlowPin      string     // the flow of the latest accepted taken
	Owner        string     // card-scope assignment
	OwnerSet     Stamp      // the assigned that set Owner
	StepOwner    string     // the board's owner of this step, from the event that opened the visit
	StepAssignee string     // step-scope assignment for this visit
	AssigneeSet  Stamp      // the assigned that set StepAssignee
	GateApproved bool       // this visit's gate passed
	Approvals    []Approval // kept across visits until their step is entered again, or left by a move or a reject
	StoppedRun   string     // the run a stopped took away
	StoppedFrom  *Place     // where the card was when it was stopped; nil unless Stopped
}

// Stamp names a record: its id, its time and the store's author.
type Stamp struct {
	Event, Author string
	At            stamp.Wall
}

func stampOf(r eventlog.Record) Stamp { return Stamp{Event: r.ID, Author: r.Author, At: r.TS} }

// Consent is the latest accepted taken: the checkout that runs the card. An Auto one
// follows the claim to the checkout that launched.
type Consent struct {
	Event, By, Machine, Checkout, Scope, Epoch string
	Auto                                       bool
}

// Approval is one accepted approved.
type Approval struct {
	Event, Step, By, Epoch string
	At                     stamp.Wall
	Run                    *string
	FingerprintHex         string
	AnsweredBy             string // who the caller said answered; decides nothing
}

// SentBack is the last accepted rejected. By is as Approval's.
type SentBack struct {
	Event, From, To, By, AnsweredBy string
}

// Place is a card's status and phase with why it is there.
type Place struct {
	Status         Status
	Phase          Phase
	Reason, Detail string
}

// AtGate reports whether the card waits for a person to pass its step's human gate.
func (c Card) AtGate() bool { return c.Status == AwaitingHuman && c.Reason == ReasonGate }

// ReasonAgentNeedsHuman is the reason of a card whose agent ended with needs_human.
const ReasonAgentNeedsHuman = "agent_needs_human"

// ReasonExitCheckNeedsHuman is the reason of a card an exit check parked with exit 76.
// It is derived at fold time from the check_result record, never stored.
const ReasonExitCheckNeedsHuman = "exit_check_needs_human"

// AgentNeedsHuman reports whether the card waits for a person the agent asked for.
func (c Card) AgentNeedsHuman() bool {
	return c.Status == AwaitingHuman && c.Reason == ReasonAgentNeedsHuman
}

func (c Card) NextSlot() string { return fmt.Sprintf("%s-%d", c.Epoch, c.Launches+c.Burned+1) }

// burn counts a claim for the next slot that the fold refused. Its page exists, so no
// other claim can take that slot name: the next claim names the slot after it.
func (c *Card) burn(r eventlog.Record) {
	var d event.ClaimedData
	if json.Unmarshal(r.Data, &d) == nil && d.Slot == c.NextSlot() {
		c.Burned++
	}
}

// EffectiveOwner is who decides the card's gates: the card owner, else this visit's
// assignee, else the step's owner; "" means anyone.
func (c Card) EffectiveOwner() string {
	switch {
	case c.Owner != "":
		return c.Owner
	case c.StepAssignee != "":
		return c.StepAssignee
	}
	return c.StepOwner
}

// MayDecide reports whether who may approve, reject or assign the card. who "" (an
// unknown author) may decide only a card nobody owns.
func (c Card) MayDecide(who string) bool {
	return c.EffectiveOwner() == "" || SameLogin(c.EffectiveOwner(), who)
}

// ConsentFor reports whether the consent is valid in checkout, and whether it is
// valid in another checkout instead.
func (c Card) ConsentFor(checkout string) (valid, elsewhere bool) {
	if c.Consent == nil {
		return false, false
	}
	own := c.Consent.Scope == "card" || c.Consent.Epoch == c.Epoch
	return own && c.Consent.Checkout == checkout, own && c.Consent.Checkout != checkout
}

// SameLogin compares two GitHub logins written with or without "github:": ai-memory
// stamps a bare username as the author. GitHub logins ignore case. An empty login
// matches nothing.
func SameLogin(a, b string) bool {
	a, b = strings.TrimPrefix(a, "github:"), strings.TrimPrefix(b, "github:")
	return a != "" && strings.EqualFold(a, b)
}

// Fold replays h. A record a guard refuses only adds a warning.
func Fold(h eventlog.History) Card { return Replay(h, nil) }

// Replay is Fold that tells accepted, when not nil, of each record no guard refused, with
// the card before and after it. The two share slices and runs: read only the scalar
// fields of before (Status, Phase, Step, Reason, GateApproved, Active.ID).
func Replay(h eventlog.History, accepted func(before, after Card, r eventlog.Record)) Card {
	c := Card{ID: h.Card}
	for _, r := range h.Records {
		if r.Tampered {
			c.warn("%s %s: the page has more than one version; its first version counts", r.Kind, r.ID)
		}
		if !r.Kind.People() && r.Author != "" && r.Actor.Kind == event.ActorHuman && !SameLogin(r.Actor.ID, r.Author) {
			c.warn("%s %s: actor %s is not the author %s", r.Kind, r.ID, r.Actor.ID, r.Author)
		}
		if c.NewerEvent == "" && newer(r.Kind) {
			c.NewerEvent = r.ID
		}
		prev := c
		why := c.apply(r)
		if why != "" {
			if r.Kind == event.Claimed {
				c.burn(r)
			}
			c.warn("ignored %s %s: %s", r.Kind, r.ID, why)
		} else if c.Status != prev.Status || c.Phase != prev.Phase || c.Reason != prev.Reason {
			c.Since = stampOf(r)
		}
		if byPerson(r) {
			c.Seen ^= idHash(r.ID)
		}
		c.Head = r.ID
		if why == "" && accepted != nil {
			accepted(prev, c, r)
		}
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
	event.StepEntered: func(c *Card, r eventlog.Record, d any) string {
		c.enterStep(r, r.Step, d.(*event.StepEnteredData).StepOwner, false)
		return ""
	},
	event.Moved: func(c *Card, r eventlog.Record, d any) string {
		if c.AtGate() {
			if why := c.gateOwner(r); why != "" {
				return why
			}
		}
		data := d.(*event.MovedData)
		c.enterStep(r, data.To, data.StepOwner, true)
		return ""
	},
	event.Claimed:     claimed,
	event.RunStarted:  started,
	event.Resumed:     started,
	event.Interrupted: interrupted,
	event.RunEnded:    runEnded,
	event.RunLimited:  runEnded,
	event.CheckResult: checkResult,
	event.Parked:      parked,
	event.CardDone:    cardDone,
	event.Stopped:     stopped,
	event.Cancelled:   cancelled,
	event.Taken:       taken,
	event.Approved:    approved,
	event.Rejected:    rejected,
	event.Assigned:    assigned,
	event.Steered:     steered,
	event.Allowed:     allowed,
}

// Grant is one file under .berimbau/ the card's agents may edit, and the person who
// first allowed it.
type Grant struct {
	Path, By string
}

// AllowedPaths is the paths of the card's grants, sorted; nil without one.
func (c Card) AllowedPaths() []string {
	var paths []string
	for _, g := range c.Allowed {
		paths = append(paths, g.Path)
	}
	return paths
}

// allowed adds a grant. A done card's is ignored, as apply ignores a cancelled one's; a
// path the writer's rules refuse grants nothing.
func allowed(c *Card, r eventlog.Record, d any) string {
	if c.Phase == Closed {
		return "the card is closed"
	}
	list := slices.Clone(c.Allowed)
	for _, p := range d.(*event.AllowedData).Paths {
		if err := event.AllowedPath(p); err != nil {
			return err.Error()
		}
		i, found := slices.BinarySearchFunc(list, p, func(g Grant, p string) int { return strings.Compare(g.Path, p) })
		if !found {
			list = slices.Insert(list, i, Grant{Path: p, By: r.Actor.ID})
		}
	}
	c.Allowed = list
	return ""
}

func steered(c *Card, r eventlog.Record, _ any) string {
	c.Steers = append(c.Steers, Steer{ID: r.ID, Text: r.Text["message"]})
	return ""
}

// dropSteers removes the pending steers that data, the end of run, says reached an agent:
// those the runner delivered, and, when the agent ended by its own answer, those its
// feedback held. A runner that says the feedback was not read keeps the latter: its
// needs_human is not the agent's.
func (c *Card) dropSteers(run Run, data *event.RunEndedData) {
	ids := data.SteerDelivered
	switch data.Outcome {
	case "done", "not_yet", "needs_human":
		if !data.FeedbackUnread {
			ids = slices.Concat(ids, run.Steers)
		}
	}
	c.Steers = slices.DeleteFunc(slices.Clone(c.Steers), func(s Steer) bool { return slices.Contains(ids, s.ID) })
}

func (c *Card) apply(r eventlog.Record) string {
	if r.Kind.Reserved() {
		return ""
	}
	f, ok := rules[r.Kind]
	switch {
	case newer(r.Kind):
		return NewerMessage
	case !ok: // a board event's kind
		return "unknown kind"
	}
	if why := personCheck(r); why != "" {
		return why
	}
	if c.Status == Cancelled && r.Kind != event.RunEnded && r.Kind != event.RunLimited {
		return "the card is cancelled"
	}
	if decisions[r.Kind] {
		if why := c.stale(r); why != "" {
			return why
		}
	}
	data, _ := event.NewData(r.Kind)
	if err := json.Unmarshal(r.Data, data); err != nil {
		return "data: " + err.Error()
	}
	return f(c, r, data)
}

// decisions are the engine's kinds that choose what the card does next. A run's own
// events (run_started, run_ended, check_result) report what happened and always count.
var decisions = map[event.Kind]bool{
	event.Claimed: true, event.StepEntered: true, event.CardDone: true, event.Parked: true,
}

// Base names the person's records this card was folded from: what an engine event writes
// as its Base. It is a digest of the set of their ids, so it does not depend on their
// order or on any clock. Engine records are left out: two engines racing are settled by
// the slot rule, and a late engine record must not undo a decision already carried out.
func (c Card) Base() string { return fmt.Sprintf("%016x", c.Seen) }

// byPerson reports whether r is a person's own decision: a people's kind that is not the
// engine's auto take, which the claim rules settle (followClaim).
func byPerson(r eventlog.Record) bool {
	if !r.Kind.People() {
		return false
	}
	var d event.TakenData
	return r.Kind != event.Taken || json.Unmarshal(r.Data, &d) != nil || !d.Auto
}

func idHash(id string) uint64 {
	h := uint64(14695981039346656037) // FNV-1a; the package stays free of I/O imports
	for i := 0; i < len(id); i++ {
		h = (h ^ uint64(id[i])) * 1099511628211
	}
	return h
}

// stale says why an engine decision is ignored: the person's records before it are not
// the ones its writer folded, so a person wrote between the writer's read and its write
// and the decision was made on an older card. An event with no Base, as
// every older one, is never stale.
func (c *Card) stale(r eventlog.Record) string {
	if r.Base == "" {
		return ""
	}
	var hex [16]byte // compared without allocating: the fold runs it on every decision
	const digits = "0123456789abcdef"
	for i := range hex {
		hex[i] = digits[c.Seen>>(60-4*uint(i))&0xf]
	}
	if r.Base == string(hex[:]) {
		return ""
	}
	return fmt.Sprintf("decided on %s, the card changed (now %s)", r.Base, c.Base())
}

// NewerMessage is what a person reads about a card with a NewerEvent.
const NewerMessage = "written by a newer berimbau: upgrade"

// newer reports whether k is a kind this berimbau does not know at all.
func newer(k event.Kind) bool { return !k.Writable() && !k.Reserved() }

// personCheck is the rule for a kind only people write: a human actor who is the
// store's author, when the store gave one.
func personCheck(r eventlog.Record) string {
	switch {
	case !r.Kind.People():
		return ""
	case r.Actor.Kind != event.ActorHuman:
		return fmt.Sprintf("%s is a person's event, written by %s %s", r.Kind, r.Actor.Kind, r.Actor.ID)
	case r.Author != "" && !SameLogin(r.Actor.ID, r.Author):
		return fmt.Sprintf("actor %s is not the author %s", r.Actor.ID, r.Author)
	}
	return ""
}

func cardCreated(c *Card, r eventlog.Record, d any) string {
	if c.Head != "" {
		return "not the first record"
	}
	data := d.(*event.CardCreatedData)
	c.Title, c.Body = r.Text["title"], r.Text["body"]
	c.Repo, c.Key = data.Repo, data.Key
	c.Creator = r.Actor.ID
	c.enterStep(r, data.Step, data.StepOwner, false)
	return ""
}

// enterStep opens a new visit to step. It drops the approvals of the step entered, and
// with dropLeft those of the step left: a move or a reject leaves a step that did not
// pass, while step_entered leaves one whose approvals later steps read.
func (c *Card) enterStep(r eventlog.Record, step, owner string, dropLeft bool) {
	left := c.Step
	c.Approvals = slices.DeleteFunc(c.Approvals, func(a Approval) bool {
		return a.Step == step || (dropLeft && a.Step == left)
	})
	c.Step, c.StepOwner = step, owner
	c.Visited = append(c.Visited, step)
	c.set(Idle, Enter)
	c.Epoch = r.ID
	c.Launches, c.Attempts, c.Resumes, c.LostResumes, c.Burned = 0, 0, 0, 0, 0
	c.Stalls, c.StallSummary, c.Limits = 0, "", 0
	c.Feedback, c.ExitPassed, c.LastRun, c.Active = nil, nil, nil, nil
	c.StepAssignee, c.AssigneeSet, c.GateApproved, c.StoppedRun, c.StoppedFrom = "", Stamp{}, false, "", nil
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
		Steers: data.Steers,
	}
	c.set(Running, Claimed)
	c.Launches++
	// A pass belongs to the run it judged: every new run starts with none.
	c.ExitPassed = nil
	c.Active = &run
	c.Open = append(c.Open, run)
	c.followClaim(r)
	return ""
}

// followClaim moves an auto consent to the checkout that won the claim. Event ids are
// ordered by each machine's clock, not by who appended first, so two auto takes can
// fold in the other order than they happened: without this the winner would run the
// agent and then hold taken_elsewhere at its exit checks. A person's take never moves.
func (c *Card) followClaim(r eventlog.Record) {
	if c.Consent == nil || !c.Consent.Auto || c.Consent.Checkout == r.Actor.Checkout {
		return
	}
	k := *c.Consent
	k.Machine, k.Checkout = r.Actor.Machine, r.Actor.Checkout
	// The engine writes the claim, so the person is the store's author; the same person
	// keeps the spelling of their take.
	if r.Author != "" && !SameLogin(r.Author, k.By) {
		k.By = r.Author
	}
	c.Consent = &k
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
	data := d.(*event.InterruptedData)
	// A resume that was lost before it started never reaches its resumed event, so
	// it is counted here: otherwise a launch that always fails never uses up max_resumes.
	// It is counted apart from Resumes: no agent ran, so the first lost resume still
	// leaves the card its resumes (a crash of the engine is not the agent's failure).
	lostResume := data.Reason == event.LaunchLost && c.Active.ResumeOf != nil
	if why := c.closeActive(r, nil, data.ResumeHex); why != "" {
		return why
	}
	c.set(Interrupted, Enter)
	if lostResume {
		c.LostResumes++
	}
	c.Detail = r.Text["detail"]
	return ""
}

func runEnded(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.RunEndedData)
	if !c.isActive(r.Run) {
		i := -1
		if r.Run != nil {
			i = slices.IndexFunc(c.Open, func(o Run) bool { return o.ID == *r.Run })
		}
		if i < 0 {
			return "the run is not open"
		}
		run := c.Open[i]
		if c.Status == Stopped && run.ID == c.StoppedRun {
			token, err := event.FromHex(data.ResumeHex)
			if err != nil {
				return "resume_hex: " + err.Error()
			}
			run.Ended, run.ResumeToken, run.ResumeHint = data, token, r.Text["resume"]
			c.LastRun = &run
		}
		c.dropSteers(run, data)
		c.closeOpen(run.ID)
		c.countLimit(r.Kind)
		return ""
	}
	active := *c.Active
	if why := c.closeActive(r, data, data.ResumeHex); why != "" {
		return why
	}
	c.dropSteers(active, data)
	c.countLimit(r.Kind)
	if r.Kind == event.RunLimited { // no agent worked: no attempt, and nobody is asked
		c.Stalls, c.StallSummary = 0, ""
		if active.ResumeOf != nil && active.Started != nil {
			c.Resumes-- // started counted it
		}
		c.set(Idle, Enter)
		return ""
	}
	if data.Outcome == "not_yet" && data.SameHead {
		c.Stalls++
		c.StallSummary = firstLine(r.Text["summary"])
	} else {
		c.Stalls, c.StallSummary = 0, ""
	}
	switch data.Outcome {
	case "done":
		c.set(Running, Exit)
		if task := r.Text["card"]; task != "" {
			c.Body = task
		}
	case "needs_human":
		c.set(AwaitingHuman, Held)
		c.Reason = ReasonAgentNeedsHuman
		// The summary's first line is the agent's question.
		c.Detail = firstLine(r.Text["summary"])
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

// countLimit keeps Limits for the end of a run, of kind k.
func (c *Card) countLimit(k event.Kind) {
	if k == event.RunLimited {
		c.Limits++
	} else {
		c.Limits = 0
	}
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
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
		c.Detail = feedback.Text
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
		c.Reason = ReasonExitCheckNeedsHuman
		c.Detail = feedback.Text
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
	c.Allowed = nil
	return ""
}

func stopped(c *Card, _ eventlog.Record, d any) string {
	if c.Phase == Closed {
		return "the card is closed"
	}
	if c.Status != Stopped {
		c.StoppedFrom = &Place{c.Status, c.Phase, c.Reason, c.Detail}
		c.StoppedRun = ""
		if run := d.(*event.StoppedData).Run; run != nil {
			c.StoppedRun = *run
		}
	}
	c.set(Stopped, Held)
	c.Active = nil
	return ""
}

func taken(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.TakenData)
	switch {
	case c.Phase == Closed:
		return "the card is closed"
	case c.Active != nil && c.Active.Checkout != r.Actor.Checkout:
		return fmt.Sprintf("run %s is active in checkout %s", c.Active.ID, c.Active.Checkout)
	}
	if data.Auto {
		// The project lock covers one checkout, so another machine may have written since
		// the tick that took the card read it. An auto take only fills a free card.
		switch _, elsewhere := c.ConsentFor(r.Actor.Checkout); {
		case c.Status != Idle:
			return "auto take: the card is " + string(c.Status)
		case elsewhere:
			return "auto take: the card is taken in checkout " + c.Consent.Checkout
		case data.Epoch != c.Epoch:
			return "auto take: the card left that visit"
		// An assigned may have been written since that tick read the card. The creator
		// is not asked: older logs hold auto takes of other people's unowned cards.
		case !c.MayDecide(r.Actor.ID):
			return "auto take: the card belongs to " + c.EffectiveOwner()
		}
	}
	if data.Renew {
		// Likewise for update: it only renews the consent it read, on the card it read.
		switch valid, _ := c.ConsentFor(r.Actor.Checkout); {
		case c.Status == Stopped:
			return "renewal: the card is stopped"
		case !valid:
			return "renewal: the consent is no longer this checkout's"
		case data.Epoch != c.Epoch:
			return "renewal: the card left that visit"
		case !c.MayDecide(r.Actor.ID):
			return "renewal: the card belongs to " + c.EffectiveOwner()
		}
	}
	c.Consent = &Consent{Event: r.ID, By: r.Actor.ID, Machine: r.Actor.Machine, Checkout: r.Actor.Checkout,
		Scope: data.Scope, Epoch: data.Epoch, Auto: data.Auto}
	c.FlowPin = data.Flow
	if c.Status == Stopped {
		c.unstop(r.Actor.Checkout)
	}
	ranElsewhere := c.LastRun != nil && c.LastRun.Checkout != r.Actor.Checkout
	// A person's ok on this visit answered the run: its exit checks go on here, and the
	// agent does not run again on an approval it already got.
	okd := slices.ContainsFunc(c.Approvals, func(a Approval) bool { return a.Step == c.Step })
	if ranElsewhere {
		c.Limits = 0 // the limit was that checkout's account's
	}
	if ranElsewhere && (c.Status == Interrupted || (c.Status == Running && c.Phase == Exit && !okd)) {
		// The run's directory, token and exit-check jobs live in its checkout, so the
		// agent runs again here, on the same attempt.
		c.set(Idle, Enter)
		c.ExitPassed, c.Resumes, c.LostResumes = nil, 0, 0
	}
	return ""
}

// unstop returns a stopped card to where it was. A run the stop took away comes back
// as interrupted, to be resumed, only in its own checkout and with a resume token.
func (c *Card) unstop(checkout string) {
	from := *c.StoppedFrom
	switch {
	case from.Status == Running && (from.Phase == Claimed || from.Phase == Agent):
		lr := c.LastRun
		if lr != nil && lr.ID == c.StoppedRun && lr.ResumeToken != "" && lr.Checkout == checkout {
			c.set(Interrupted, Enter)
		} else {
			c.set(Idle, Enter)
		}
	default:
		c.set(from.Status, from.Phase)
		c.Reason, c.Detail = from.Reason, from.Detail
	}
	c.Resumes, c.LostResumes = 0, 0
	c.StoppedRun, c.StoppedFrom = "", nil
}

func approved(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.ApprovedData)
	if why := c.decision(r, data.Epoch); why != "" {
		return why
	}
	switch {
	case !c.AtGate() && !c.AgentNeedsHuman():
		return "the card is not at a gate or waiting on a person the agent asked for"
	case !event.IsHex(data.FingerprintHex):
		return "fingerprint_hex is not lowercase hex"
	}
	// An agent's needs_human is answered, not a gate passed: the step's own gate, if it
	// has one, still waits after the exit checks.
	gate := c.AtGate()
	c.Approvals = append(c.Approvals, Approval{Event: r.ID, Step: c.Step, By: r.Actor.ID, Epoch: data.Epoch, At: r.TS,
		Run: data.Run, FingerprintHex: data.FingerprintHex, AnsweredBy: data.AnsweredBy})
	c.GateApproved = c.GateApproved || gate
	c.set(Running, Exit)
	return ""
}

func rejected(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.RejectedData)
	reason := r.Text["reason"]
	if why := c.decision(r, data.Epoch); why != "" {
		return why
	}
	switch {
	case c.Status != AwaitingHuman && c.Status != Failed && c.Status != Done &&
		c.Status != Running && c.Status != Idle && c.Status != Interrupted:
		return "the card is " + string(c.Status) + ": only a running, idle, interrupted, waiting, failed or done card can be sent back (`move` resumes a stopped one)"
	case strings.TrimSpace(reason) == "":
		return "no reason"
	}
	c.enterStep(r, data.To, data.StepOwner, true)
	c.SentBack = &SentBack{Event: r.ID, From: data.From, To: data.To, By: r.Actor.ID, AnsweredBy: data.AnsweredBy}
	c.Feedback = &Feedback{From: r.ID, Source: "reject", Text: reason}
	return ""
}

func assigned(c *Card, r eventlog.Record, d any) string {
	data := d.(*event.AssignedData)
	switch {
	case c.Phase == Closed:
		return "the card is closed"
	case !c.MayDecide(r.Author):
		return fmt.Sprintf("the card belongs to %s, not %s", c.EffectiveOwner(), cmp.Or(r.Author, "an unknown author"))
	}
	switch data.Scope {
	case "card":
		c.Owner, c.OwnerSet = data.To, stampOf(r)
	case "step":
		if data.Epoch != c.Epoch {
			return fmt.Sprintf("epoch %s is not this visit %s", data.Epoch, c.Epoch)
		}
		c.StepAssignee, c.AssigneeSet = data.To, stampOf(r)
	default:
		return fmt.Sprintf("scope %q is not card or step", data.Scope)
	}
	return ""
}

// decision is the guard every gate decision shares: it is about this visit, and its
// author may decide the card. The author is the store's; with none, only a card
// nobody owns may be decided.
func (c *Card) decision(r eventlog.Record, epoch string) string {
	if epoch != c.Epoch {
		return fmt.Sprintf("epoch %s is not this visit %s", epoch, c.Epoch)
	}
	return c.gateOwner(r)
}

// gateOwner is why r's author may not decide the card's gate, or "".
func (c *Card) gateOwner(r eventlog.Record) string {
	if c.MayDecide(r.Author) {
		return ""
	}
	return fmt.Sprintf("the gate of step %s belongs to %s, not %s", c.Step, c.EffectiveOwner(), cmp.Or(r.Author, "an unknown author"))
}

func cancelled(c *Card, _ eventlog.Record, _ any) string {
	c.set(Cancelled, Closed)
	c.Active, c.Allowed = nil, nil
	return ""
}

// set moves the card to status/phase; Reason and Detail describe the old status, so
// they go.
func (c *Card) set(s Status, p Phase) {
	c.Status, c.Phase, c.Reason, c.Detail = s, p, "", ""
}

func (c *Card) useAttempt() {
	c.Attempts++
	c.Resumes, c.LostResumes = 0, 0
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

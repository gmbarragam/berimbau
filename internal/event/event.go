// Package event defines the event envelope, the data each kind carries and the rules
// a value must follow to reach the store unchanged. It does no I/O.
package event

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"berimbau/internal/stamp"
)

type Kind string

const (
	CardCreated Kind = "card_created"
	StepEntered Kind = "step_entered"
	Moved       Kind = "moved"
	Claimed     Kind = "claimed"
	RunStarted  Kind = "run_started"
	Resumed     Kind = "resumed"
	RunEnded    Kind = "run_ended"
	// RunLimited ends, in RunEnded's place, a run that a usage limit refused and that
	// runs again after the reset. It carries no time: that stays in the run's meta.json.
	RunLimited  Kind = "run_limited"
	CheckResult Kind = "check_result"
	Interrupted Kind = "interrupted"
	Parked      Kind = "parked"
	CardDone    Kind = "card_done"
	Stopped     Kind = "stopped"
	Steered     Kind = "steered"
	Allowed     Kind = "allowed"
	Cancelled   Kind = "cancelled"

	// People. FlowVersionSet is a board kind.
	Taken          Kind = "taken"
	Approved       Kind = "approved"
	Rejected       Kind = "rejected"
	Assigned       Kind = "assigned"
	FlowVersionSet Kind = "flow_version_set"

	// Reserved: decoded and kept, folded as no-ops until their step. MemberAdded is a
	// board kind.
	MemberAdded Kind = "member_added"
	CardEdited  Kind = "card_edited"
)

// FlowBehind is a kind only notifiers see: the upstream's .berimbau/ is ahead of the
// board's flow. It is never written, so it is not in specs or Kinds.
const FlowBehind Kind = "flow_behind"

const (
	ActorHuman  = "human"
	ActorAgent  = "agent"
	ActorEngine = "engine"
)

// Actor is who wrote an event and where. Machine is for people; Checkout, lowercase
// hex, names the checkout of the project the engine ran in, so a run belongs to the
// one checkout whose run directories hold it. Events written before it existed have
// none.
type Actor struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Machine  string `json:"machine"`
	Checkout string `json:"checkout,omitempty"`
}

type Event struct {
	ID     string     `json:"id"`
	TS     stamp.Wall `json:"ts"`
	Card   string     `json:"card"`
	Kind   Kind       `json:"kind"`
	Step   string     `json:"step"`
	Run    *string    `json:"run"`
	Actor  Actor      `json:"actor"`
	Engine string     `json:"engine"`
	Flow   string     `json:"flow"`
	// Base, on an engine event that decides what a card does next, names the records the
	// writer had folded (state.Card.Base). The fold ignores the decision when the records
	// before it are others: the card changed after the writer read it. A person's event
	// never carries one, and an event without it, every one written before it existed,
	// always folds.
	Base string            `json:"base,omitempty"`
	Data json.RawMessage   `json:"data"`
	Text map[string]string `json:"-"`
}

// StepOwner and Role, on each event that opens a visit, are the board's owner of the
// step entered ("" = none) and its role ("" = execution), so neither the fold nor the
// report reads the board.
type CardCreatedData struct {
	Step      string `json:"step"`
	StepOwner string `json:"step_owner"`
	Role      string `json:"role"`
	Repo      string `json:"repo,omitempty"` // a name of the board's [repos], never a path
	Key       string `json:"key,omitempty"`  // the caller's name for the card; one key names one card
}

type StepEnteredData struct {
	From      string `json:"from"`
	Cause     string `json:"cause"`
	StepOwner string `json:"step_owner"`
	Role      string `json:"role"`
}

type MovedData struct {
	From      string `json:"from"`
	To        string `json:"to"`
	StepOwner string `json:"step_owner"`
	Role      string `json:"role"`
}

type StoppedData struct {
	Run *string `json:"run"`
}

type CancelledData struct {
	Run *string `json:"run"`
}

type CheckRun struct {
	Check   string  `json:"check"`
	Index   int     `json:"index"`
	Outcome string  `json:"outcome"`
	Code    int     `json:"code"`
	Ms      int64   `json:"ms"`
	Models  []Usage `json:"models,omitempty"` // the job's usage.json rows, role RoleCheck; absent when it left none
}

type ClaimedData struct {
	Slot     string     `json:"slot"`
	Agent    string     `json:"agent"`
	Entry    int        `json:"entry"`
	Attempt  int        `json:"attempt"`
	ResumeOf *string    `json:"resume_of"`
	Enter    []CheckRun `json:"enter"`
	When     []CheckRun `json:"when"`
	// Steers is the ids of the pending steered events put in this run's feedback.
	Steers []string `json:"steers,omitempty"`
}

type ProcID struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// RunStartedData is also the data of Resumed.
type RunStartedData struct {
	Agent       string     `json:"agent"`
	AgentSHA256 string     `json:"agent_sha256"`
	Attempt     int        `json:"attempt"`
	ResumeOf    *string    `json:"resume_of"`
	Supervisor  ProcID     `json:"supervisor"`
	PGID        int        `json:"pgid"`
	StartedAt   stamp.Wall `json:"started_at"`
	Deadline    stamp.Wall `json:"deadline"`
}

type Usage struct {
	TokensIn   int64   `json:"tokens_in"`
	TokensOut  int64   `json:"tokens_out"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Cost       float64 `json:"cost"`
	Model      string  `json:"model"`
	Role       string  `json:"role,omitempty"` // "" for the agent itself, RoleScribe for its scribe, RoleCheck for a check
}

// Roles of a usage row other than the agent's own.
const (
	RoleScribe = "scribe" // the runner's scribe call, from meta.json
	RoleCheck  = "check"  // a check's own spend, from its usage.json; set by the engine, never read from the file
)

// MaxModels is the most per-model usage rows a run_ended or a check run keeps.
const MaxModels = 8

// OutcomeLimited is the outcome of a run_limited.
const OutcomeLimited = "limited"

// RunEndedData is the data of run_ended and run_limited.
type RunEndedData struct {
	Outcome        string     `json:"outcome"`
	ExitCode       int        `json:"exit_code"`
	Signal         string     `json:"signal"`
	Agent          string     `json:"agent"`
	AgentSHA256    string     `json:"agent_sha256"`
	Attempt        int        `json:"attempt"`
	StartedAt      stamp.Wall `json:"started_at"`
	EndedAt        stamp.Wall `json:"ended_at"`
	DurationMs     int64      `json:"duration_ms"`
	Usage          *Usage     `json:"usage"`
	Models         []Usage    `json:"models"` // meta.json models, at most MaxModels; absent on old pages
	ResumeHex      string     `json:"resume_hex"`
	FingerprintHex string     `json:"fingerprint_hex"`
	// SameHead is that the run's working directory had the same HEAD at launch and at
	// finish. False when unknown, as on old pages.
	SameHead bool `json:"same_head,omitempty"`
	// SteerDelivered is the ids of the steered events the runner delivered to this run.
	SteerDelivered []string `json:"steer_delivered,omitempty"`
	// FeedbackUnread is meta.json's feedback_unread: no agent read the run's feedback, so
	// the steer messages it held stay pending.
	FeedbackUnread bool `json:"feedback_unread,omitempty"`
}

// SteeredData is a person's correction to the card's agent; its text is `message`.
type SteeredData struct {
	Run string `json:"run,omitempty"` // the active run when it was sent, "" without one
}

// AllowedData is a person's grant: the card's agents may edit these files under
// .berimbau/.
type AllowedData struct {
	Paths []string `json:"paths"`
}

// AllowedPath says why p cannot be granted, or nil: a clean relative path under
// .berimbau/, not under .berimbau/runs/, with no control or glob character.
func AllowedPath(p string) error {
	why := ""
	first, rest, _ := strings.Cut(p, "/")
	sub, _, _ := strings.Cut(rest, "/")
	switch {
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		why = "has a control character"
	case strings.ContainsAny(p, "*?["):
		why = "has a glob character: name each file"
	case p != path.Clean(p):
		why = "is not a clean path"
	case first != ".berimbau" || rest == "":
		why = "is not a file under .berimbau/"
	case slices.Contains(strings.Split(p, "/"), ".."):
		why = "has .."
	case strings.EqualFold(sub, "runs"):
		why = "is under .berimbau/runs/, which holds the runs' own files"
	}
	if why == "" {
		return nil
	}
	return fmt.Errorf("%q %s", p, why)
}

type CheckResultData struct {
	Phase  string  `json:"phase"`
	Entry  int     `json:"entry"`
	ForRun *string `json:"for_run"`
	CheckRun
}

// LaunchLost is the Reason of an interrupted event for a claimed run that never got
// its proc.json.
const LaunchLost = "launch_lost"

type InterruptedData struct {
	Reason    string `json:"reason"`
	Agent     string `json:"agent"`
	ResumeHex string `json:"resume_hex"`
}

type ParkedData struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// CardDoneData says how the card ended. Landed is the check that saw the work already
// delivered (exit 77), absent when the card passed its last step. Its text `output` is
// that check's first stdout line.
type CardDoneData struct {
	Landed *CheckRun `json:"landed,omitempty"`
}

// TakenData is a person's consent that the checkout in Actor.Checkout runs the card,
// given by their `take`, by their config's auto_take, or renewed by their `update`.
type TakenData struct {
	Scope string `json:"scope"`           // card | step, from config.toml at take time
	Flow  string `json:"flow"`            // the active tree the card is pinned to
	Epoch string `json:"epoch"`           // the visit it was taken in; scope step holds only while it lasts
	Auto  bool   `json:"auto,omitempty"`  // a tick took it under auto_take
	Renew bool   `json:"renew,omitempty"` // an update moved this checkout's consent to Flow
}

// ApprovedData passes the gate of the visit Epoch. Its text is `note`.
type ApprovedData struct {
	Epoch          string  `json:"epoch"`
	Run            *string `json:"run"`             // the last run judged; null in a checks-only step
	FingerprintHex string  `json:"fingerprint_hex"` // that run's run_ended fingerprint_hex
	// AnsweredBy is who the caller says answered. A claim: no check reads it.
	AnsweredBy string `json:"answered_by,omitempty"`
}

// RejectedData sends the card from From back into To. Its text is `reason`.
type RejectedData struct {
	Epoch     string `json:"epoch"`
	From      string `json:"from"`
	To        string `json:"to"`
	StepOwner string `json:"step_owner"`
	Role      string `json:"role"`
	// AnsweredBy is as ApprovedData's.
	AnsweredBy string `json:"answered_by,omitempty"`
}

// AssignedData sets the card owner (scope card) or this visit's assignee (scope step).
type AssignedData struct {
	To    string `json:"to"` // github:<login>, or "" to clear
	Scope string `json:"scope"`
	Epoch string `json:"epoch"`
}

// FlowVersionSetData makes Tree the board's active flow version. Prev is the active
// tree its writer saw, so of two racing sets only one applies.
type FlowVersionSetData struct {
	Tree      string `json:"tree"`
	Commit    string `json:"commit"`
	Prev      string `json:"prev"`
	MinEngine string `json:"min_engine"`
}

// spec is what a writable kind carries: its data struct and its text sections, in
// the order they are written.
type spec struct {
	data func() any
	text []string
}

var specs = map[Kind]spec{
	CardCreated: {func() any { return new(CardCreatedData) }, []string{"title", "body"}},
	StepEntered: {func() any { return new(StepEnteredData) }, nil},
	Moved:       {func() any { return new(MovedData) }, []string{"reason"}},
	Claimed:     {func() any { return new(ClaimedData) }, nil},
	RunStarted:  {func() any { return new(RunStartedData) }, nil},
	Resumed:     {func() any { return new(RunStartedData) }, nil},
	RunEnded:    {func() any { return new(RunEndedData) }, []string{"resume", "summary", "decisions", "changes", "card"}},
	RunLimited:  {func() any { return new(RunEndedData) }, []string{"resume", "summary", "decisions", "changes", "card"}},
	CheckResult: {func() any { return new(CheckResultData) }, []string{"output"}},
	Interrupted: {func() any { return new(InterruptedData) }, []string{"resume", "detail"}},
	Parked:      {func() any { return new(ParkedData) }, []string{"detail"}},
	CardDone:    {func() any { return new(CardDoneData) }, []string{"output"}},
	Stopped:     {func() any { return new(StoppedData) }, []string{"reason"}},
	Cancelled:   {func() any { return new(CancelledData) }, []string{"reason"}},
	Steered:     {func() any { return new(SteeredData) }, []string{"message"}},
	Allowed:     {func() any { return new(AllowedData) }, nil},

	Taken:          {func() any { return new(TakenData) }, nil},
	Approved:       {func() any { return new(ApprovedData) }, []string{"note"}},
	Rejected:       {func() any { return new(RejectedData) }, []string{"reason"}},
	Assigned:       {func() any { return new(AssignedData) }, nil},
	FlowVersionSet: {func() any { return new(FlowVersionSetData) }, nil},
}

var reserved = map[Kind]bool{MemberAdded: true, CardEdited: true}

// Kinds lists the kinds this version writes.
func Kinds() []Kind {
	return []Kind{CardCreated, StepEntered, Moved, Claimed, RunStarted, Resumed, RunEnded, RunLimited, CheckResult,
		Interrupted, Parked, CardDone, Stopped, Cancelled, Taken, Approved, Rejected, Assigned, FlowVersionSet, Steered, Allowed}
}

// Board reports whether k is about the board, not a card: no card, step or run.
func (k Kind) Board() bool { return k == FlowVersionSet || k == MemberAdded }

// People reports whether only a person may write k: the fold accepts it only from a
// human actor who is the store's author.
func (k Kind) People() bool {
	switch k {
	case Approved, Rejected, Assigned, Moved, Stopped, Cancelled, Taken, FlowVersionSet, Steered, Allowed:
		return true
	}
	return false
}

// Writable reports whether this version can write k.
func (k Kind) Writable() bool { _, ok := specs[k]; return ok }

// Reserved reports whether k is a later step's kind: readable, not yet writable.
func (k Kind) Reserved() bool { return reserved[k] }

// TextNames is the fixed set of text sections k may carry, in written order.
func TextNames(k Kind) []string { return specs[k].text }

// NewData returns a pointer to the zero data struct of a writable kind.
func NewData(k Kind) (any, bool) {
	s, ok := specs[k]
	if !ok {
		return nil, false
	}
	return s.data(), true
}

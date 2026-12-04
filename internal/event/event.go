// Package event defines the event envelope, the data each kind carries and the rules
// a value must follow to reach the store unchanged. It does no I/O.
package event

import (
	"encoding/json"
	"time"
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
	CheckResult Kind = "check_result"
	Interrupted Kind = "interrupted"
	Parked      Kind = "parked"
	CardDone    Kind = "card_done"
	Stopped     Kind = "stopped"
	Cancelled   Kind = "cancelled"

	// Reserved: decoded and kept, folded as no-ops until their step.
	Approved       Kind = "approved"
	Rejected       Kind = "rejected"
	Assigned       Kind = "assigned"
	FlowVersionSet Kind = "flow_version_set"
	MemberAdded    Kind = "member_added"
	CardEdited     Kind = "card_edited"
)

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
	ID     string            `json:"id"`
	TS     time.Time         `json:"ts"`
	Card   string            `json:"card"`
	Kind   Kind              `json:"kind"`
	Step   string            `json:"step"`
	Run    *string           `json:"run"`
	Actor  Actor             `json:"actor"`
	Engine string            `json:"engine"`
	Flow   string            `json:"flow"`
	Data   json.RawMessage   `json:"data"`
	Text   map[string]string `json:"-"`
}

type CardCreatedData struct {
	Step string `json:"step"`
}

type StepEnteredData struct {
	From  string `json:"from"`
	Cause string `json:"cause"`
}

type MovedData struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type StoppedData struct {
	Run *string `json:"run"`
}

type CancelledData struct {
	Run *string `json:"run"`
}

type CheckRun struct {
	Check   string `json:"check"`
	Index   int    `json:"index"`
	Outcome string `json:"outcome"`
	Code    int    `json:"code"`
	Ms      int64  `json:"ms"`
}

type ClaimedData struct {
	Slot     string     `json:"slot"`
	Agent    string     `json:"agent"`
	Entry    int        `json:"entry"`
	Attempt  int        `json:"attempt"`
	ResumeOf *string    `json:"resume_of"`
	Enter    []CheckRun `json:"enter"`
	When     []CheckRun `json:"when"`
}

type ProcID struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// RunStartedData is also the data of Resumed.
type RunStartedData struct {
	Agent       string    `json:"agent"`
	AgentSHA256 string    `json:"agent_sha256"`
	Attempt     int       `json:"attempt"`
	ResumeOf    *string   `json:"resume_of"`
	Supervisor  ProcID    `json:"supervisor"`
	PGID        int       `json:"pgid"`
	StartedAt   time.Time `json:"started_at"`
	Deadline    time.Time `json:"deadline"`
}

type Usage struct {
	TokensIn   int64   `json:"tokens_in"`
	TokensOut  int64   `json:"tokens_out"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	Cost       float64 `json:"cost"`
	Model      string  `json:"model"`
}

type RunEndedData struct {
	Outcome        string    `json:"outcome"`
	ExitCode       int       `json:"exit_code"`
	Signal         string    `json:"signal"`
	Agent          string    `json:"agent"`
	AgentSHA256    string    `json:"agent_sha256"`
	Attempt        int       `json:"attempt"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at"`
	DurationMs     int64     `json:"duration_ms"`
	Usage          *Usage    `json:"usage"`
	ResumeHex      string    `json:"resume_hex"`
	FingerprintHex string    `json:"fingerprint_hex"`
}

type CheckResultData struct {
	Phase  string  `json:"phase"`
	Entry  int     `json:"entry"`
	ForRun *string `json:"for_run"`
	CheckRun
}

type InterruptedData struct {
	Reason    string `json:"reason"`
	Agent     string `json:"agent"`
	ResumeHex string `json:"resume_hex"`
}

type ParkedData struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type CardDoneData struct{}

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
	RunEnded:    {func() any { return new(RunEndedData) }, []string{"resume"}},
	CheckResult: {func() any { return new(CheckResultData) }, []string{"output"}},
	Interrupted: {func() any { return new(InterruptedData) }, []string{"resume"}},
	Parked:      {func() any { return new(ParkedData) }, []string{"detail"}},
	CardDone:    {func() any { return new(CardDoneData) }, nil},
	Stopped:     {func() any { return new(StoppedData) }, []string{"reason"}},
	Cancelled:   {func() any { return new(CancelledData) }, []string{"reason"}},
}

var reserved = map[Kind]bool{
	Approved: true, Rejected: true, Assigned: true, FlowVersionSet: true, MemberAdded: true, CardEdited: true,
}

// Kinds lists the kinds this version writes.
func Kinds() []Kind {
	return []Kind{CardCreated, StepEntered, Moved, Claimed, RunStarted, Resumed, RunEnded, CheckResult,
		Interrupted, Parked, CardDone, Stopped, Cancelled}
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

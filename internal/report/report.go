// Package report rebuilds a card's merge-decision record from its history
// alone. It is pure and never reads the board: each visit's role was recorded on the
// event that opened it. The same history gives the same bytes on any machine.
package report

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// Roles a visit can have. A visit recorded without one is an execution visit.
const (
	RolePlan       = "plan"
	RoleExecution  = "execution"
	RoleValidation = "validation"
)

// Report is what Build gathers; Markdown renders it.
type Report struct {
	Card                string
	Status, Step, Owner string           // from the fold; the title is in the request, fenced
	Created             *eventlog.Record // card_created; nil when its page is missing
	Visits              []*Visit
	Rounds              []*Round
	Decisions           []Decision
	Totals              []event.Usage // per model and role, by model then role
	Total               event.Usage   // every row of every run and check, summed in id order
	Skipped             []eventlog.Skip
	Warnings            []string // the fold's
	AsOf                string   // the last record id
	Landed              *Landing // nil unless a landed check ended the card
}

// Visit is one stay in a step, opened by an accepted card_created, step_entered,
// moved or rejected.
type Visit struct {
	Epoch, Step, Role string
	Runs              []*Run  // claimed in this visit, in claim order
	Checks            []Check // exit check results recorded in this visit
}

type Run struct {
	ID, Agent, SHA string
	Attempt        int
	Lines          []string // enter and when checks that spent, resumed and interrupted, one line each
	Ended          *event.RunEndedData
	Text           map[string]string // run_ended's
	Checks         []Check           // exit checks that judged this run
	Interrupted    bool              // it has an interrupted record
}

type Check struct {
	ID string
	event.CheckRun
	ForRun string // "" in a checks-only step
	Output string
}

// Round is one review round: a failing exit check, the fix that followed, and how it ended.
type Round struct {
	N     int
	Step  string
	Check Check
	Fix   *Run
	End   string
	Human *Decision // the people event that followed a loop cap
}

type Decision struct {
	ID    string
	Kind  event.Kind
	Step  string
	Who   string
	At    stamp.Wall
	What  string // the kind's facts, one line
	Label string // the name of Text
	Text  string
	// AnsweredBy is who the caller said answered an approval or a rejection, beside
	// Who and never instead of it.
	AnsweredBy string
}

// Build reads h in id order. It never looks at a clock or the board.
func Build(h eventlog.History) Report {
	recs := slices.Clone(h.Records)
	slices.SortStableFunc(recs, func(a, b eventlog.Record) int { return strings.Compare(a.ID, b.ID) })
	h.Records = recs
	c := state.Fold(h)
	rep := Report{Card: h.Card, Status: string(c.Status), Step: c.Step,
		Owner: c.EffectiveOwner(), Warnings: c.Warnings}
	rep.Skipped = slices.Clone(h.Skipped)
	slices.SortFunc(rep.Skipped, func(a, b eventlog.Skip) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Why, b.Why))
	})
	b := builder{rep: &rep, runs: map[string]*Run{}, totals: map[event.Usage]*event.Usage{}}
	for i, r := range recs {
		if v := b.opens(recs[:i+1], h.Card); v != nil {
			b.enter(v, r)
		}
		b.add(r)
		rep.AsOf = r.ID
	}
	if b.round != nil && b.round.End == "" {
		b.round.End = "open"
	}
	rep.Landed = LandingOf(recs, c.Status)
	for _, t := range b.totals {
		rep.Totals = append(rep.Totals, *t)
	}
	slices.SortFunc(rep.Totals, func(x, y event.Usage) int {
		return cmp.Or(strings.Compare(x.Model, y.Model), strings.Compare(x.Role, y.Role))
	})
	return rep
}

// Landing is the check that ended a card because its work was already delivered, and
// the line it printed, "" when it printed none.
type Landing struct{ Check, Line string }

// String is the landing as one line.
func (l Landing) String() string {
	s := "check " + l.Check + " saw the work already delivered"
	if l.Line != "" {
		s += ": " + l.Line
	}
	return s
}

// LandingOf is how a done card with these records, in id order, ended; nil when it is
// not done or passed its last step. The first card_done since the card was last
// reopened is the one the fold applied.
func LandingOf(recs []eventlog.Record, status state.Status) *Landing {
	var done *eventlog.Record
	for i, r := range recs {
		switch r.Kind {
		case event.CardDone:
			if done == nil {
				done = &recs[i]
			}
		case event.Moved, event.Rejected, event.StepEntered:
			done = nil
		}
	}
	var d event.CardDoneData
	if status != state.Done || done == nil || json.Unmarshal(done.Data, &d) != nil || d.Landed == nil {
		return nil
	}
	return &Landing{Check: d.Landed.Check, Line: done.Text["output"]}
}

type builder struct {
	rep       *Report
	visit     *Visit
	runs      map[string]*Run              // lookup only; order lives in Visit.Runs
	totals    map[event.Usage]*event.Usage // keyed by Model and Role alone
	round     *Round                       // the latest round of the current visit
	waitHuman *Round                       // a round whose loop cap waits for the next people event
}

// opens returns the visit recs' last record opens, or nil: the fold must accept it as
// the new epoch, so a stale reject or a refused move opens nothing.
func (b *builder) opens(recs []eventlog.Record, card string) *Visit {
	r := recs[len(recs)-1]
	var role string
	switch r.Kind {
	case event.CardCreated:
		role = roleOf[event.CardCreatedData](r, func(d *event.CardCreatedData) string { return d.Role })
	case event.StepEntered:
		role = roleOf[event.StepEnteredData](r, func(d *event.StepEnteredData) string { return d.Role })
	case event.Moved:
		role = roleOf[event.MovedData](r, func(d *event.MovedData) string { return d.Role })
	case event.Rejected:
		role = roleOf[event.RejectedData](r, func(d *event.RejectedData) string { return d.Role })
	default:
		return nil
	}
	c := state.Fold(eventlog.History{Card: card, Records: recs})
	if c.Epoch != r.ID {
		return nil
	}
	return &Visit{Epoch: r.ID, Step: c.Step, Role: cmp.Or(role, RoleExecution)}
}

func roleOf[T any](r eventlog.Record, get func(*T) string) string {
	d := new(T)
	if json.Unmarshal(r.Data, d) != nil {
		return ""
	}
	return get(d)
}

func (b *builder) enter(v *Visit, r eventlog.Record) {
	if b.round != nil && b.round.End == "" {
		b.round.End = "left the step (" + string(r.Kind) + ")"
	}
	b.round = nil
	b.visit = v
	b.rep.Visits = append(b.rep.Visits, v)
}

func (b *builder) add(r eventlog.Record) {
	if r.Kind == event.CardCreated && b.rep.Created == nil {
		rec := r
		b.rep.Created = &rec
	}
	if b.visit == nil { // the card_created page is missing: the rest still lands somewhere
		b.enter(&Visit{Step: r.Step, Role: RoleExecution}, r)
	}
	if b.waitHuman != nil && r.Kind.People() {
		d := decision(r)
		b.waitHuman.Human, b.waitHuman = &d, nil
	}
	switch r.Kind {
	case event.Claimed:
		var d event.ClaimedData
		_ = json.Unmarshal(r.Data, &d)
		run := b.run(r)
		run.Agent, run.Attempt = d.Agent, d.Attempt
		b.claimedChecks(run, "enter", d.Enter)
		b.claimedChecks(run, "when", d.When)
	case event.RunStarted, event.Resumed:
		var d event.RunStartedData
		_ = json.Unmarshal(r.Data, &d)
		run := b.run(r)
		run.Agent, run.SHA, run.Attempt = cmp.Or(d.Agent, run.Agent), d.AgentSHA256, d.Attempt
		if r.Kind == event.Resumed {
			run.Lines = append(run.Lines, fmt.Sprintf("resumed run %s at %s", deref(d.ResumeOf), stampText(r.TS)))
		}
	case event.Interrupted:
		var d event.InterruptedData
		_ = json.Unmarshal(r.Data, &d)
		run := b.run(r)
		run.Interrupted = true
		run.Lines = append(run.Lines, fmt.Sprintf("interrupted (%s) at %s", d.Reason, stampText(r.TS)))
	case event.RunEnded, event.RunLimited:
		d := new(event.RunEndedData)
		_ = json.Unmarshal(r.Data, d)
		run := b.run(r)
		run.Ended, run.Text = d, r.Text
		run.Agent, run.Attempt = cmp.Or(d.Agent, run.Agent), cmp.Or(d.Attempt, run.Attempt)
		run.SHA = cmp.Or(d.AgentSHA256, run.SHA)
		for _, u := range rows(d) {
			b.count(u)
		}
		// A limited run fixed nothing: no agent ran.
		if rd := b.round; r.Kind == event.RunEnded && rd != nil && rd.End == "" && rd.Fix == nil && b.visitOf(run) == b.visit {
			rd.Fix = run
		}
	case event.CheckResult:
		b.check(r)
	case event.CardDone:
		var d event.CardDoneData
		_ = json.Unmarshal(r.Data, &d)
		if d.Landed != nil {
			for _, u := range d.Landed.Models {
				b.count(u)
			}
		}
	case event.Parked:
		var d event.ParkedData
		_ = json.Unmarshal(r.Data, &d)
		if d.Reason == "attempts_exhausted" && b.round != nil && b.round.End == "" {
			b.round.End = "loop cap hit, human stepped in"
			b.waitHuman = b.round
		}
	}
	switch r.Kind {
	case event.Taken, event.Approved, event.Rejected, event.Moved, event.Assigned, event.Stopped, event.Cancelled, event.Parked, event.Steered, event.Allowed:
		b.rep.Decisions = append(b.rep.Decisions, decision(r))
	}
}

// run is r's run, created in the current visit the first time any record names it.
func (b *builder) run(r eventlog.Record) *Run {
	id := deref(r.Run)
	if run, ok := b.runs[id]; ok {
		return run
	}
	run := &Run{ID: id}
	b.runs[id] = run
	b.visit.Runs = append(b.visit.Runs, run)
	return run
}

func (b *builder) visitOf(run *Run) *Visit {
	for _, v := range b.rep.Visits {
		if slices.Contains(v.Runs, run) {
			return v
		}
	}
	return nil
}

func (b *builder) check(r eventlog.Record) {
	var d event.CheckResultData
	_ = json.Unmarshal(r.Data, &d)
	for _, u := range d.Models {
		b.count(u)
	}
	if d.Phase != "exit" {
		return
	}
	ck := Check{ID: r.ID, CheckRun: d.CheckRun, ForRun: deref(d.ForRun), Output: r.Text["output"]}
	b.visit.Checks = append(b.visit.Checks, ck)
	if d.ForRun != nil {
		if run, ok := b.runs[*d.ForRun]; ok {
			run.Checks = append(run.Checks, ck)
		}
	}
	rd := b.round
	switch d.Outcome {
	case "pass":
		if rd != nil && rd.End == "" && rd.Check.Check == d.Check {
			rd.End = "passed (" + d.Check + ")"
		}
	case "fail", "needs_human":
		n := len(b.rep.Rounds) + 1
		if rd != nil && rd.End == "" {
			rd.End = fmt.Sprintf("failed again (round %d)", n)
		}
		b.round = &Round{N: n, Step: b.visit.Step, Check: ck}
		b.rep.Rounds = append(b.rep.Rounds, b.round)
	}
}

// claimedChecks counts what the enter or when checks a claim recorded spent, and
// gives each that spent a line on the run.
func (b *builder) claimedChecks(run *Run, phase string, cks []event.CheckRun) {
	for _, ck := range cks {
		if len(ck.Models) == 0 {
			continue
		}
		for _, u := range ck.Models {
			b.count(u)
		}
		run.Lines = append(run.Lines, phase+" "+checkLine(Check{CheckRun: ck}))
	}
}

// rows are a run's usage rows: its models, or for a page written before them, its
// usage total as one row.
func rows(d *event.RunEndedData) []event.Usage {
	if len(d.Models) > 0 {
		return d.Models
	}
	if d.Usage != nil {
		return []event.Usage{*d.Usage}
	}
	return nil
}

func (b *builder) count(u event.Usage) {
	k := event.Usage{Model: u.Model, Role: u.Role}
	t, ok := b.totals[k]
	if !ok {
		t = &k
		b.totals[k] = t
	}
	for _, s := range []*event.Usage{t, &b.rep.Total} {
		s.TokensIn += u.TokensIn
		s.TokensOut += u.TokensOut
		s.CacheRead += u.CacheRead
		s.CacheWrite += u.CacheWrite
		s.Cost += u.Cost
	}
}

func decision(r eventlog.Record) Decision {
	d := Decision{ID: r.ID, Kind: r.Kind, Step: r.Step, Who: who(r), At: r.TS}
	data, _ := event.NewData(r.Kind)
	if data != nil {
		_ = json.Unmarshal(r.Data, data)
	}
	switch v := data.(type) {
	case *event.TakenData:
		d.What = "consent " + v.Scope
		if v.Auto {
			d.What += " automatic"
		}
	case *event.ApprovedData:
		d.What, d.Label = "run "+cmp.Or(deref(v.Run), "(none)"), "note"
		d.AnsweredBy = v.AnsweredBy
	case *event.RejectedData:
		d.What, d.Label = "from "+v.From+" to "+v.To, "reason"
		d.AnsweredBy = v.AnsweredBy
	case *event.MovedData:
		d.What, d.Label = "from "+v.From+" to "+v.To, "reason"
	case *event.AssignedData:
		d.What = v.Scope + " to " + cmp.Or(v.To, "(none)")
	case *event.StoppedData:
		d.What, d.Label = "run "+cmp.Or(deref(v.Run), "(none)"), "reason"
	case *event.CancelledData:
		d.What, d.Label = "run "+cmp.Or(deref(v.Run), "(none)"), "reason"
	case *event.ParkedData:
		d.What, d.Label = v.Status+": "+v.Reason, "detail"
	case *event.AllowedData:
		d.What = strings.Join(v.Paths, " ")
	case *event.SteeredData:
		d.What, d.Label = "run "+cmp.Or(v.Run, "(none)"), "message"
	}
	if d.Label != "" {
		d.Text = r.Text[d.Label]
	}
	return d
}

// who is the store's author of r, else its actor marked unverified.
func who(r eventlog.Record) string {
	if r.Author != "" {
		return r.Author
	}
	return r.Actor.ID + " (unverified)"
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

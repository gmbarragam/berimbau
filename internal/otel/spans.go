// Package otel turns a card's history and its run files into OpenTelemetry spans and
// posts them as OTLP/HTTP JSON. A card is a trace; docs/otel.md is the table of spans
// and attributes. Every id is a hash of card and event ids, so the same history
// always gives the same trace.
package otel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// The span kinds.
const (
	KindCard        = "card"
	KindStep        = "step"
	KindRun         = "run"
	KindCheck       = "check"
	KindParked      = "parked"
	KindInterrupted = "interrupted"
)

// The results of the CI/CD semantic conventions that berimbau maps to.
const (
	resultSuccess      = "success"
	resultFailure      = "failure"
	resultError        = "error"
	resultTimeout      = "timeout"
	resultCancellation = "cancellation"
	resultSkip         = "skip"
)

// Span is one span. Attrs values are string, int64, float64 or bool; a value that is
// not known has no key.
type Span struct {
	TraceID, SpanID, ParentID string
	Kind                      string // one of the Kind constants
	Name                      string
	Event                     event.Kind // the kind of the event that closed it
	Closer                    string     // the id of that event: notify posts the spans its event closes
	Start, End                time.Time
	Attrs                     map[string]any
}

// Source is where a card's spans are read from.
type Source struct {
	Board string // the project's root; its base name is cicd.pipeline.name
	Runs  string // the project's .berimbau/runs
}

func traceID(card string) string {
	s := sha256.Sum256([]byte(card))
	return hex.EncodeToString(s[:16])
}

func spanID(kind, eventID string, index int) string {
	s := sha256.Sum256(fmt.Appendf(nil, "%s%s%d", kind, eventID, index))
	return hex.EncodeToString(s[:8])
}

// at is a stored stamp as the time a span carries. It is shown by a viewer and never
// orders anything here.
func at(w stamp.Wall) time.Time { return w.WallClock() }

// span is start to end, never negative: the wall clock can step back between two reads.
func span(kind string, start, end time.Time) Span {
	if end.Before(start) {
		end = start
	}
	return Span{Kind: kind, Start: start, End: end, Attrs: map[string]any{}}
}

// visit is the step visit a card is in while its history is replayed.
type visit struct {
	epoch, step string
	start       time.Time
}

// Spans is every closed span of the card, in the order its events closed them. A
// card that was done and then moved again has its card span twice, under one id:
// the last one is the whole.
func (src Source) Spans(h eventlog.History) []Span {
	var out []Span
	var v visit
	// runs is the visit each run was claimed in: a move or a cancel can end the visit
	// before the run's run_ended arrives.
	runs := map[string]visit{}
	var created time.Time
	var createdID string
	emit := func(s Span, r eventlog.Record) {
		s.TraceID = traceID(h.Card)
		s.Event, s.Closer = r.Kind, r.ID
		s.Attrs["cicd.pipeline.name"] = filepath.Base(src.Board)
		s.Attrs["cicd.pipeline.run.id"] = h.Card
		if r.Flow != "" {
			s.Attrs["berimbau.flow"] = r.Flow
		}
		if r.Actor.Machine != "" {
			s.Attrs["host.name"] = r.Actor.Machine
		}
		out = append(out, s)
	}
	parent := func() string { return spanID(KindStep, v.epoch, 0) }
	closed := func(c state.Card) bool { return c.Status == state.Done || c.Status == state.Cancelled }

	state.Replay(h, func(before, after state.Card, r eventlog.Record) {
		t := at(r.TS)
		if r.Kind == event.CardCreated {
			created, createdID = t, r.ID
		}
		switch r.Kind {
		case event.RunEnded:
			if d, ok := decode[event.RunEndedData](r); ok && r.Run != nil {
				s := src.run(h.Card, *r.Run, d)
				of := runs[*r.Run]
				s.SpanID, s.ParentID = spanID(KindRun, r.ID, 0), spanID(KindStep, of.epoch, 0)
				s.Name = "run " + of.step
				s.Attrs["cicd.pipeline.task.name"] = of.step
				s.Attrs["cicd.pipeline.task.run.id"] = *r.Run
				emit(s, r)
			}
		case event.CheckResult:
			if d, ok := decode[event.CheckResultData](r); ok {
				s := src.check(h.Card, r, d.Phase, d.Index, d.CheckRun)
				s.SpanID, s.ParentID = spanID(KindCheck, r.ID, d.Index), parent()
				emit(s, r)
			}
		case event.Claimed:
			if r.Run != nil {
				runs[*r.Run] = v
			}
			if d, ok := decode[event.ClaimedData](r); ok {
				for _, l := range []struct {
					phase string
					runs  []event.CheckRun
				}{{"enter", d.Enter}, {"when", d.When}} {
					for i, c := range l.runs {
						s := src.check(h.Card, r, l.phase, i, c)
						s.SpanID, s.ParentID = spanID(KindCheck+"-"+l.phase, r.ID, i), parent()
						emit(s, r)
					}
				}
			}
		case event.CardDone:
			if d, ok := decode[event.CardDoneData](r); ok && d.Landed != nil {
				s := src.check(h.Card, r, "*", d.Landed.Index, *d.Landed)
				s.SpanID, s.ParentID = spanID(KindCheck, r.ID, d.Landed.Index), parent()
				emit(s, r)
			}
		case event.Parked:
			if d, ok := decode[event.ParkedData](r); ok {
				s := span(KindParked, t, t)
				s.SpanID, s.ParentID, s.Name = spanID(KindParked, r.ID, 0), parent(), "parked"
				s.Attrs["berimbau.park.reason"] = d.Reason
				emit(s, r)
			}
		case event.Interrupted:
			if d, ok := decode[event.InterruptedData](r); ok {
				s := span(KindInterrupted, t, t)
				s.SpanID, s.ParentID, s.Name = spanID(KindInterrupted, r.ID, 0), parent(), "interrupted"
				s.Attrs["berimbau.agent"] = d.Agent
				emit(s, r)
			}
		}

		ends := closed(after) && !closed(before)
		moved := after.Epoch != before.Epoch
		if v.epoch != "" && (ends || moved) {
			s := span(KindStep, v.start, t)
			s.SpanID, s.ParentID, s.Name = parent(), spanID(KindCard, createdID, 0), v.step
			s.Attrs["cicd.pipeline.task.name"] = v.step
			s.Attrs["cicd.pipeline.task.run.id"] = v.epoch
			outcome, result := visitEnd(r.Kind)
			s.Attrs["berimbau.outcome"], s.Attrs["cicd.pipeline.task.run.result"] = outcome, result
			emit(s, r)
			v = visit{}
		}
		if moved && !closed(after) {
			v = visit{epoch: after.Epoch, step: after.Step, start: t}
		}
		if ends {
			s := span(KindCard, created, t)
			s.SpanID, s.Name = spanID(KindCard, createdID, 0), "card"
			outcome, result := visitEnd(r.Kind)
			s.Attrs["berimbau.outcome"], s.Attrs["cicd.pipeline.result"] = outcome, result
			emit(s, r)
		}
	})
	return out
}

// visitEnd is how a visit or a card ended, from the event that ended it: the raw
// outcome is that event's kind.
func visitEnd(k event.Kind) (outcome, result string) {
	switch k {
	case event.StepEntered, event.CardDone:
		return string(k), resultSuccess
	case event.Cancelled:
		return string(k), resultCancellation
	case event.Moved:
		// A person's move goes either way, and the history alone does not say which.
		return string(k), resultSkip
	}
	return string(k), resultFailure // rejected: sent back
}

// result maps a run's or a check's outcome to the nearest result of the conventions.
func result(outcome string) string {
	switch contract.Class(outcome) {
	case contract.ClassDone, contract.ClassLanded, "pass":
		return resultSuccess
	case contract.ClassNotYet, "fail":
		return resultFailure
	case contract.ClassNeedsHuman:
		return resultSkip
	case contract.ClassTimeout:
		return resultTimeout
	case contract.ClassStopped, "cancelled", "superseded": // the last two: a run the engine closed
		return resultCancellation
	}
	return resultError
}

func decode[T any](r eventlog.Record) (T, bool) {
	var d T
	return d, json.Unmarshal(r.Data, &d) == nil
}

func (src Source) run(card, run string, d event.RunEndedData) Span {
	s := span(KindRun, at(d.StartedAt), at(d.EndedAt))
	s.Attrs["berimbau.outcome"] = d.Outcome
	s.Attrs["cicd.pipeline.task.run.result"] = result(d.Outcome)
	s.Attrs["berimbau.agent"] = d.Agent
	s.Attrs["berimbau.attempt"] = int64(d.Attempt)
	dir := filepath.Join(src.Runs, card, run)
	if spec, err := contract.ReadSpec(dir); err == nil && spec.Timeout > 0 {
		s.Attrs["berimbau.run.timeout_s"] = int64(spec.Timeout / time.Second)
	}
	if ex, err := contract.ReadExit(dir); err == nil {
		s.Attrs["berimbau.run.timed_out"] = ex.TimedOut || d.Outcome == string(contract.ClassTimeout)
		resources(s.Attrs, ex.Resources)
	}
	return s
}

// check is a check's span: the kept exit record's end, or without one the event's
// time, less what the check took. phase "*" is either phase that can land a card.
func (src Source) check(card string, r eventlog.Record, phase string, index int, c event.CheckRun) Span {
	end := at(r.TS)
	phases := []string{phase}
	if phase == "*" {
		phases = []string{"enter", "exit"}
	}
	var kept *contract.Exit
	for _, p := range phases {
		if ex, err := contract.ReadKept(contract.KeptCheck(src.Runs, card, r.ID, p, index)); err == nil {
			kept, end = &ex, at(ex.EndedAt)
			break
		}
	}
	s := span(KindCheck, end.Add(-time.Duration(c.Ms)*time.Millisecond), end)
	s.Name = c.Check
	s.Attrs["cicd.pipeline.task.name"] = c.Check
	s.Attrs["cicd.pipeline.task.run.id"] = r.ID
	s.Attrs["berimbau.outcome"] = c.Outcome
	s.Attrs["cicd.pipeline.task.run.result"] = result(c.Outcome)
	if kept != nil {
		resources(s.Attrs, kept.Resources)
	}
	return s
}

func resources(a map[string]any, r *contract.Resources) {
	if r == nil {
		return
	}
	a["berimbau.run.cpu.user_s"] = float64(r.UserMs) / 1000
	a["berimbau.run.cpu.system_s"] = float64(r.SysMs) / 1000
	a["berimbau.run.memory.peak_bytes"] = r.PeakRSSBytes
	a["berimbau.run.io.read_bytes"] = r.ReadBytes
	a["berimbau.run.io.write_bytes"] = r.WriteBytes
	if r.Load1Start != nil {
		a["berimbau.machine.load1_start"] = *r.Load1Start
	}
	if r.Load1End != nil {
		a["berimbau.machine.load1_end"] = *r.Load1End
	}
}

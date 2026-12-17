package otel

import (
	"slices"

	"berimbau/internal/contract"
	"berimbau/internal/event"
)

// remoteNumbers are the attributes that leave the machine as the numbers they are.
var remoteNumbers = []string{
	"berimbau.attempt",
	"berimbau.run.cpu.user_s", "berimbau.run.cpu.system_s", "berimbau.run.memory.peak_bytes",
	"berimbau.run.io.read_bytes", "berimbau.run.io.write_bytes",
	"berimbau.machine.load1_start", "berimbau.machine.load1_end",
}

// remoteWords are the string attributes that leave the machine, each only with one of
// these values: a person's own string never matches by key alone.
var remoteWords = map[string][]string{
	"berimbau.outcome": {
		string(contract.ClassStopped), string(contract.ClassTimeout), string(contract.ClassDone),
		string(contract.ClassNotYet), string(contract.ClassNeedsHuman), string(contract.ClassFailed),
		string(contract.ClassLanded), "pass", "fail", "cancelled", "superseded",
		string(event.StepEntered), string(event.Moved), string(event.Rejected), string(event.CardDone), string(event.Cancelled),
	},
	"cicd.pipeline.task.run.result": results,
	"cicd.pipeline.result":          results,
}

var results = []string{resultSuccess, resultFailure, resultError, resultTimeout, resultCancellation, resultSkip}

// Remote is spans as they may leave the machine. Each is built anew from the allowlist:
// the hashed ids, the times, the span and event kinds, and the attributes above. A span
// is named by its kind, so no card, step, check, agent, board or host name is in it.
func Remote(spans []Span) []Span {
	out := make([]Span, len(spans))
	for i, s := range spans {
		a := map[string]any{"berimbau.span.kind": s.Kind, "berimbau.event.kind": string(s.Event)}
		for _, k := range remoteNumbers {
			switch v := s.Attrs[k].(type) {
			case int64, float64:
				a[k] = v
			}
		}
		for k, words := range remoteWords {
			if v, ok := s.Attrs[k].(string); ok && slices.Contains(words, v) {
				a[k] = v
			}
		}
		out[i] = Span{TraceID: s.TraceID, SpanID: s.SpanID, ParentID: s.ParentID, Kind: s.Kind,
			Name: s.Kind, Event: s.Event, Start: s.Start, End: s.End, Attrs: a}
	}
	return out
}

package otel

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/event"
)

func TestRemoteHoldsNoText(t *testing.T) {
	const mark = "ZZMARK"
	c := &card{}
	c.add(event.CardCreated, mark+"step", nil, event.CardCreatedData{Step: mark + "step"})
	run := "r1"
	c.add(event.Claimed, mark+"step", &run, event.ClaimedData{Slot: "s", Agent: mark + "agent", Attempt: 1})
	c.add(event.RunEnded, mark+"step", &run, event.RunEndedData{Outcome: mark + "outcome", Agent: mark + "agent", Attempt: 1})
	c.add(event.CheckResult, mark+"step", &run, event.CheckResultData{Phase: "exit", ForRun: &run,
		CheckRun: event.CheckRun{Check: mark + "check", Outcome: "pass", Ms: 1}})
	c.add(event.Parked, mark+"step", nil, event.ParkedData{Status: "awaiting_human", Reason: mark + "reason"})
	c.add(event.Cancelled, mark+"step", nil, event.CancelledData{})
	for i := range c.h.Records {
		c.h.Records[i].Actor.Machine = mark + "host"
	}
	runs := filepath.Join(t.TempDir(), mark+"path")
	dir := filepath.Join(runs, c.h.Card, run)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := contract.WriteExit(dir, contract.Exit{Resources: &contract.Resources{UserMs: 5}}); err != nil {
		t.Fatal(err)
	}
	spans := Source{Board: "/x/" + mark + "board", Runs: runs}.Spans(c.h)
	// Whatever a later attribute holds, it does not leave unless it is listed.
	for _, s := range spans {
		s.Attrs["berimbau.title"] = mark + "title"
		s.Attrs["berimbau.body"] = mark + "body"
	}
	body, err := Encode(Remote(spans))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), mark) {
		t.Errorf("text left the machine: %s", body)
	}
	var payload struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct{}
			}
		}
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	allowed := []string{"berimbau.span.kind", "berimbau.event.kind", "berimbau.outcome", "cicd.pipeline.task.run.result",
		"cicd.pipeline.result", "berimbau.attempt", "berimbau.run.cpu.user_s", "berimbau.run.cpu.system_s",
		"berimbau.run.memory.peak_bytes", "berimbau.run.io.read_bytes", "berimbau.run.io.write_bytes",
		"berimbau.machine.load1_start", "berimbau.machine.load1_end"}
	// Every field of the payload, at any depth: a new resource or span field fails here
	// whether or not it holds a marker.
	fields := []string{"resourceSpans", "resource", "attributes", "key", "value", "stringValue", "intValue", "doubleValue",
		"scopeSpans", "scope", "name", "spans", "traceId", "spanId", "parentSpanId", "kind", "startTimeUnixNano", "endTimeUnixNano"}
	var whole any
	if err := json.Unmarshal(body, &whole); err != nil {
		t.Fatal(err)
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, v := range x {
				if !slices.Contains(fields, k) {
					t.Errorf("field %s is not allowed", k)
				}
				walk(v)
			}
			if k, ok := x["key"].(string); ok && k != "service.name" && !slices.Contains(allowed, k) {
				t.Errorf("key %s is not allowed", k)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(whole)
	sent := payload.ResourceSpans[0].ScopeSpans[0].Spans
	if len(sent) != len(spans) {
		t.Fatalf("%d spans sent of %d", len(sent), len(spans))
	}
}

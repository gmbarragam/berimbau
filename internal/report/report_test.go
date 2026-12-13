package report_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/report"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

var update = flag.Bool("update", false, "rewrite testdata/*.md from the current output")

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { c.t = c.t.Add(time.Second); return c.t }

const checkout = "a7d73cf459c3585b"

var (
	engineActor = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop", Checkout: checkout}
	ana         = event.Actor{Kind: event.ActorHuman, ID: "github:ana", Machine: "laptop", Checkout: checkout}
)

// story writes a card's history the way the engine would, one record at a time, with
// a fixed clock and seeded ids.
type story struct {
	t    *testing.T
	log  *eventlog.Log
	h    eventlog.History
	step string
	runs int
}

func newStory(t *testing.T, step, role string) *story {
	clk := &clock{t: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	s := &story{t: t, step: step, log: &eventlog.Log{IDs: idstest.NewSeeded(clk, 7), Clock: clk, Engine: "0.5.0", Flow: "9f2c1e0d"}}
	e := s.event(ana, event.CardCreated, nil, event.CardCreatedData{Step: step, Role: role},
		map[string]string{"title": "Fix the `login` redirect", "body": "Users land on /home after login.\n\n```\nGET /login -> 302 /home\n```"})
	s.h.Card = e.Card
	return s
}

func (s *story) event(actor event.Actor, k event.Kind, run *string, data any, text map[string]string) eventlog.Record {
	s.log.Actor = actor
	head := ""
	if n := len(s.h.Records); n > 0 {
		head = s.h.Records[n-1].ID
	}
	e := s.log.NewEvent(s.h.Card, head, k, s.step, run, data, text)
	r := eventlog.Record{Event: e, Path: "cards/" + e.Card + "/events/" + e.ID + ".md", Author: "github:ana"}
	s.h.Records = append(s.h.Records, r)
	return r
}

func (s *story) card() state.Card { return state.Fold(s.h) }

// launch claims and starts a run of agent after the enter checks that passed for it;
// resumeOf makes it a resume.
func (s *story) launch(agent string, resumeOf *string, enter ...event.CheckRun) *string {
	c := s.card()
	s.runs++
	run := s.log.IDs.New(c.Head)
	attempt := c.Attempts + 1
	s.event(engineActor, event.Claimed, &run, event.ClaimedData{Slot: c.NextSlot(), Agent: agent, Attempt: attempt, ResumeOf: resumeOf, Enter: enter}, nil)
	k := event.RunStarted
	if resumeOf != nil {
		k = event.Resumed
	}
	now := stamp.Of(s.log.Clock.Now().UTC())
	s.event(engineActor, k, &run, event.RunStartedData{Agent: agent, AgentSHA256: strings.Repeat("0123456789abcdef", 4),
		Attempt: attempt, ResumeOf: resumeOf, StartedAt: now, Deadline: now.Add(time.Hour)}, nil)
	return &run
}

// end closes run with outcome after ms, its usage rows and text.
func (s *story) end(run *string, outcome string, ms int64, models []event.Usage, text map[string]string) {
	c := s.card()
	var r *state.Run
	if c.Active != nil && c.Active.ID == *run {
		r = c.Active
	}
	for i := range c.Open {
		if c.Open[i].ID == *run {
			r = &c.Open[i]
		}
	}
	started := r.Started.StartedAt
	var total *event.Usage
	for _, m := range models {
		if total == nil {
			total = &event.Usage{Model: m.Model} // meta.json's main model
		}
		total.TokensIn += m.TokensIn
		total.TokensOut += m.TokensOut
		total.Cost += m.Cost
	}
	code := map[string]int{"done": 0, "failed": 1, "stopped": 143}[outcome]
	s.event(engineActor, event.RunEnded, run, event.RunEndedData{Outcome: outcome, ExitCode: code, Agent: r.Agent,
		AgentSHA256: r.Started.AgentSHA256, Attempt: r.Attempt, StartedAt: started,
		EndedAt: started.Add(time.Duration(ms) * time.Millisecond), DurationMs: ms, Usage: total, Models: models,
		ResumeHex: "7365737331"}, text)
}

// check records an exit check's result and what its models cost.
func (s *story) check(run *string, name string, index int, outcome string, ms int64, output string, models ...event.Usage) {
	code := map[string]int{"pass": 0, "fail": 1, "needs_human": 76}[outcome]
	var text map[string]string
	if output != "" {
		text = map[string]string{"output": output}
	}
	s.event(engineActor, event.CheckResult, run, event.CheckResultData{Phase: "exit", ForRun: run,
		CheckRun: event.CheckRun{Check: name, Index: index, Outcome: outcome, Code: code, Ms: ms, Models: models}}, text)
}

func (s *story) enter(step, role string) {
	from := s.step
	s.step = step
	s.event(engineActor, event.StepEntered, nil, event.StepEnteredData{From: from, Cause: s.card().Head, Role: role}, nil)
}

func (s *story) done() { s.event(engineActor, event.CardDone, nil, event.CardDoneData{}, nil) }

func opus(cost float64, in, out int64) event.Usage {
	return event.Usage{Model: "claude-opus-5-5", Cost: cost, TokensIn: in, TokensOut: out}
}
func haiku(cost float64, in, out int64) event.Usage {
	return event.Usage{Model: "claude-haiku-4-5", Cost: cost, TokensIn: in, TokensOut: out}
}
func scribe(u event.Usage) event.Usage {
	u.Role = event.RoleScribe
	return u
}
func check(u event.Usage) event.Usage {
	u.Role = event.RoleCheck
	return u
}
func sonnet(cost float64, in, out int64) event.Usage {
	return event.Usage{Model: "claude-sonnet-5", Cost: cost, TokensIn: in, TokensOut: out, CacheRead: 1000, CacheWrite: 10}
}

// plan runs the plan step: the planner hands in the task, and the card moves to fix.
func (s *story) plan() {
	run := s.launch("planner", nil)
	s.end(run, "done", 42_000, []event.Usage{opus(0.31, 12000, 900)}, map[string]string{
		"summary":   "Read the auth flow; the redirect target is hardcoded.",
		"decisions": "Keep the session cookie; change only the redirect.",
		"card":      "Task: redirect to the `next` parameter after login, falling back to /home.",
	})
	s.enter("fix", "execution")
}

func straight(t *testing.T) eventlog.History {
	s := newStory(t, "plan", "plan")
	s.plan()
	run := s.launch("fixer", nil, event.CheckRun{Check: "ready", Outcome: "pass", Ms: 3_000,
		Models: []event.Usage{check(haiku(0.0002, 200, 10))}})
	s.end(run, "done", 3_723_000, []event.Usage{opus(0.12345, 50000, 4000), sonnet(0.00005, 10, 20), haiku(0.0011, 3000, 100),
		scribe(haiku(0.0004, 800, 50))},
		map[string]string{"summary": "Redirect now honours next.", "changes": "head 1111 → 2222\n auth.go | 4 ++--", "decisions": ""})
	s.check(run, "review", 0, "pass", 84_120, "", check(haiku(0.0123, 4000, 300)), check(opus(0.05, 900, 80)))
	s.enter("validate", "validation")
	s.check(nil, "tests", 0, "pass", 2_500, "")
	s.done()
	return s.h
}

func reviewTwice(t *testing.T) eventlog.History {
	s := newStory(t, "fix", "")
	findings := []string{"finding: X is not escaped", "finding: Y leaks ``` a fence"}
	for i := range 3 {
		run := s.launch("fixer", nil)
		s.end(run, "done", int64(60_000*(i+1)), []event.Usage{opus(0.1, 1000, 100)},
			map[string]string{"summary": []string{"first try", "escaped X", "closed Y"}[i], "changes": "diff " + string(rune('a'+i))})
		if i < 2 {
			s.check(run, "review", 0, "fail", 5_000, findings[i])
		} else {
			s.check(run, "review", 0, "pass", 5_000, "")
		}
	}
	s.done()
	return s.h
}

func loopCapReject(t *testing.T) eventlog.History {
	s := newStory(t, "fix", "execution")
	for i := range 2 {
		run := s.launch("fixer", nil)
		s.end(run, "done", 30_000, []event.Usage{opus(0.2, 2000, 200)}, map[string]string{"summary": "attempt " + string(rune('1'+i))})
		s.check(run, "review", 0, "fail", 1_000, "finding: still wrong")
	}
	s.event(engineActor, event.Parked, nil, event.ParkedData{Status: "awaiting_human", Reason: "attempts_exhausted"},
		map[string]string{"detail": "2 attempts used"})
	c := s.card()
	s.event(ana, event.Rejected, nil, event.RejectedData{Epoch: c.Epoch, From: "fix", To: "fix", Role: "execution"},
		map[string]string{"reason": "Use the shared escaper instead."})
	run := s.launch("fixer", nil)
	s.end(run, "done", 30_000, []event.Usage{opus(0.2, 2000, 200)}, map[string]string{"summary": "used the shared escaper"})
	s.check(run, "review", 0, "pass", 1_000, "")
	s.done()
	return s.h
}

func gateApprove(t *testing.T) eventlog.History {
	s := newStory(t, "fix", "")
	run := s.launch("fixer", nil)
	s.end(run, "done", 1_500, nil, map[string]string{"summary": "done"})
	s.enter("validate", "validation")
	s.check(nil, "tests", 0, "pass", 12_000, "")
	s.check(nil, "lint", 1, "fail", 900, "lint: x declared and not used")
	s.check(nil, "tests", 0, "pass", 11_000, "")
	s.check(nil, "lint", 1, "pass", 900, "")
	s.event(engineActor, event.Parked, nil, event.ParkedData{Status: "awaiting_human", Reason: "gate"}, nil)
	c := s.card()
	s.event(ana, event.Approved, nil, event.ApprovedData{Epoch: c.Epoch}, map[string]string{"note": "ship it"})
	s.done()
	return s.h
}

func stopResume(t *testing.T) eventlog.History {
	s := newStory(t, "fix", "execution")
	s.event(ana, event.Taken, nil, event.TakenData{Scope: "card", Flow: "9f2c1e0d", Epoch: s.h.Card}, nil)
	run := s.launch("fixer", nil)
	s.event(ana, event.Stopped, run, event.StoppedData{Run: run}, map[string]string{"reason": "lunch"})
	s.end(run, "stopped", 600_000, []event.Usage{opus(0.05, 500, 50)}, map[string]string{"summary": "(stopped)"})
	s.event(ana, event.Taken, nil, event.TakenData{Scope: "card", Flow: "9f2c1e0d", Epoch: s.h.Card}, nil)
	again := s.launch("fixer", run)
	s.end(again, "done", 120_000, []event.Usage{opus(0.07, 700, 70)}, map[string]string{"summary": "finished"})
	s.check(again, "review", 0, "pass", 1_000, "")
	s.done()
	return s.h
}

func tampered(t *testing.T) eventlog.History {
	h := gateApprove(t)
	h.Records[2].Tampered = true
	h.Skipped = []eventlog.Skip{
		{Path: "cards/" + h.Card + "/events/zzz.md", Why: eventlog.Undecodable},
		{Path: "cards/" + h.Card + "/events/01aaa.md", Why: eventlog.TamperedUnrecoverable},
	}
	return h
}

// oldPages is the straight run as written before role and models existed: every visit
// reads as execution, each run's usage total is its one row, and checks spend nothing.
func oldPages(t *testing.T) eventlog.History {
	h := straight(t)
	for i, r := range h.Records {
		switch r.Kind {
		case event.CardCreated:
			h.Records[i].Data = json.RawMessage(`{"step":"plan","step_owner":""}`)
		case event.StepEntered:
			var d event.StepEnteredData
			if err := json.Unmarshal(r.Data, &d); err != nil {
				t.Fatal(err)
			}
			h.Records[i].Data, _ = json.Marshal(map[string]string{"from": d.From, "cause": d.Cause, "step_owner": ""})
		case event.RunEnded:
			var m map[string]any
			if err := json.Unmarshal(r.Data, &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "models")
			b, _ := json.Marshal(m)
			h.Records[i].Data = b
			h.Records[i].Text = map[string]string{"resume": r.Text["resume"]}
		case event.CheckResult:
			var m map[string]any
			if err := json.Unmarshal(r.Data, &m); err != nil {
				t.Fatal(err)
			}
			delete(m, "models")
			h.Records[i].Data, _ = json.Marshal(m)
		case event.Claimed:
			var d event.ClaimedData
			if err := json.Unmarshal(r.Data, &d); err != nil {
				t.Fatal(err)
			}
			for j := range d.Enter {
				d.Enter[j].Models = nil
			}
			h.Records[i].Data, _ = json.Marshal(d)
		}
	}
	return h
}

var scenarios = []struct {
	name    string
	history func(*testing.T) eventlog.History
}{
	{"straight", straight},
	{"review-twice", reviewTwice},
	{"loop-cap-reject", loopCapReject},
	{"gate-approve", gateApprove},
	{"stop-resume", stopResume},
	{"tampered", tampered},
	{"old-pages", oldPages},
}

func TestGolden(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			got := report.Build(sc.history(t)).Markdown()
			path := filepath.Join("testdata", sc.name+".md")
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("report differs from %s (rerun with -update to accept):\n%s", path, got)
			}
		})
	}
}

// TestSameHistorySameBytes: building again, from records in another order, or with
// every time in another zone gives the same bytes.
func TestSameHistorySameBytes(t *testing.T) {
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			h := sc.history(t)
			want := report.Build(h).Markdown()
			for i := range 20 {
				if got := report.Build(h).Markdown(); !bytes.Equal(got, want) {
					t.Fatalf("build %d differs", i)
				}
			}
			shuffled := h
			shuffled.Records = slices.Clone(h.Records)
			rand.New(rand.NewSource(1)).Shuffle(len(shuffled.Records), func(i, j int) {
				shuffled.Records[i], shuffled.Records[j] = shuffled.Records[j], shuffled.Records[i]
			})
			shuffled.Skipped = slices.Clone(h.Skipped)
			slices.Reverse(shuffled.Skipped)
			if got := report.Build(shuffled).Markdown(); !bytes.Equal(got, want) {
				t.Fatalf("shuffled input differs:\n%s", got)
			}
			if got := report.Build(inZone(h, time.FixedZone("offset", 5*3600+1800))).Markdown(); !bytes.Equal(got, want) {
				t.Fatalf("offset clock differs:\n%s", got)
			}
		})
	}
}

// inZone moves every time in h, envelope and data, to loc: the same instants on a
// machine whose clock reads another zone.
func inZone(h eventlog.History, loc *time.Location) eventlog.History {
	out := h
	out.Records = slices.Clone(h.Records)
	for i := range out.Records {
		r := &out.Records[i]
		r.TS = stamp.Of(r.TS.WallClock().In(loc))
		switch r.Kind {
		case event.RunEnded:
			var d event.RunEndedData
			_ = json.Unmarshal(r.Data, &d)
			d.StartedAt, d.EndedAt = stamp.Of(d.StartedAt.WallClock().In(loc)), stamp.Of(d.EndedAt.WallClock().In(loc))
			r.Data, _ = json.Marshal(d)
		}
	}
	return out
}

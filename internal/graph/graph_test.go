package graph_test

import (
	"bytes"
	"flag"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/graph"
	"berimbau/internal/ids"
	"berimbau/internal/state"
)

var update = flag.Bool("update", false, "rewrite testdata/* from the current output")

type clock struct{ t time.Time }

func (c *clock) Now() time.Time { c.t = c.t.Add(time.Second); return c.t }

var (
	engineActor = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop", Checkout: "a7d73cf459c3585b"}
	ana         = event.Actor{Kind: event.ActorHuman, ID: "github:ana", Machine: "laptop", Checkout: "a7d73cf459c3585b"}
)

// story writes a card's history the way the engine would, with a fixed clock and
// seeded ids.
type story struct {
	log  *eventlog.Log
	h    eventlog.History
	step string
}

func newStory(step string) *story {
	clk := &clock{t: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	s := &story{step: step, log: &eventlog.Log{IDs: ids.NewSeeded(clk, 7), Clock: clk, Engine: "0.5.0", Flow: "9f2c1e0d"}}
	r := s.event(ana, event.CardCreated, nil, event.CardCreatedData{Step: step}, map[string]string{"title": "a card"})
	s.h.Card = r.Card
	return s
}

func (s *story) event(actor event.Actor, k event.Kind, run *string, data any, text map[string]string) eventlog.Record {
	s.log.Actor = actor
	head := ""
	if n := len(s.h.Records); n > 0 {
		head = s.h.Records[n-1].ID
	}
	e := s.log.NewEvent(s.h.Card, head, k, s.step, run, data, text)
	r := eventlog.Record{Event: e, Author: "github:ana"}
	s.h.Records = append(s.h.Records, r)
	return r
}

func (s *story) card() state.Card { return state.Fold(s.h) }

func (s *story) claim() *string {
	c := s.card()
	run := s.log.IDs.New(c.Head)
	s.event(engineActor, event.Claimed, &run, event.ClaimedData{Slot: c.NextSlot(), Agent: "a", Attempt: c.Attempts + 1}, nil)
	return &run
}

func (s *story) end(run *string, outcome string) {
	s.event(engineActor, event.RunEnded, run, event.RunEndedData{Outcome: outcome}, nil)
}

// ran is a run that ended done, so the card is in its exit checks.
func (s *story) ran() *string {
	run := s.claim()
	s.end(run, "done")
	return run
}

func (s *story) check(phase string, run *string, outcome, output string) {
	s.event(engineActor, event.CheckResult, run, event.CheckResultData{Phase: phase, ForRun: run,
		CheckRun: event.CheckRun{Check: "review", Outcome: outcome}}, map[string]string{"output": output})
}

func (s *story) enter(step string) {
	from := s.step
	s.step = step
	s.event(engineActor, event.StepEntered, nil, event.StepEnteredData{From: from}, nil)
}

func (s *story) done() { s.event(engineActor, event.CardDone, nil, event.CardDoneData{}, nil) }

func (s *story) park(status state.Status, reason string) {
	s.event(engineActor, event.Parked, nil, event.ParkedData{Status: string(status), Reason: reason}, nil)
}

func (s *story) approve() {
	s.event(ana, event.Approved, nil, event.ApprovedData{Epoch: s.card().Epoch, FingerprintHex: "ab"}, nil)
}

func (s *story) reject(to, reason string) {
	c := s.card()
	s.step = to
	s.event(ana, event.Rejected, nil, event.RejectedData{Epoch: c.Epoch, From: c.Step, To: to}, map[string]string{"reason": reason})
}

func (s *story) stop() { s.event(ana, event.Stopped, nil, event.StoppedData{}, nil) }

// testBoard is plan → build (gate) → review → validate (checks only).
func testBoard() *board.Board {
	agents := []board.AgentEntry{{Name: "a"}}
	checks := []board.CheckRef{{Check: "review"}}
	return &board.Board{Steps: []board.Step{
		{ID: "plan", Agents: agents, Next: "build"},
		{ID: "build", Agents: agents, Exit: checks, Gate: "human", Next: "review"},
		{ID: "review", Agents: agents, Enter: checks, Exit: checks, Next: "validate"},
		{ID: "validate", Exit: checks},
	}}
}

func failingBoard() *board.Board {
	b := testBoard()
	failed := "failed"
	b.Defaults.OnExhausted = &failed
	return b
}

// onBoard asserts that every move of tr is an edge of engine.Transitions(b).
func onBoard(t *testing.T, b *board.Board, tr graph.Trail) {
	t.Helper()
	edges := engine.Transitions(b)
	for m := range tr.Taken {
		if !slices.ContainsFunc(edges, func(e engine.Edge) bool { return e.From == m.From && e.To == m.To && e.On == m.On }) {
			t.Errorf("Follow took %v, which is not an edge of the board", m)
		}
	}
}

type moves = map[graph.Move]int

func mv(from, to, on string) graph.Move { return graph.Move{From: from, To: to, On: on} }

var (
	created  = mv("@new", "plan", "new")
	toBuild  = mv("plan", "build", "exit_pass")
	atGate   = mv("build", "@human", "exit_pass")
	approved = mv("@human", "review", "gate_approve")
	toValid  = mv("review", "validate", "exit_pass")
	finished = mv("validate", "@done", "done")
	retried  = mv("review", "review", "exit_fail")
)

// atReview is a card that has just entered review.
func atReview() *story {
	s := newStory("plan")
	s.ran()
	s.enter("build")
	s.ran()
	s.park(state.AwaitingHuman, engine.ReasonGate)
	s.approve()
	s.enter("review")
	return s
}

// reached are the moves of atReview, with more added.
func reached(more ...graph.Move) moves {
	m := moves{created: 1, toBuild: 1, atGate: 1, approved: 1}
	for _, x := range more {
		m[x]++
	}
	return m
}

func atValidate() *story {
	s := atReview()
	s.ran()
	s.enter("validate")
	return s
}

func TestFollow(t *testing.T) {
	before := []string{"build", "plan"}
	cases := []struct {
		name   string
		board  *board.Board
		story  func() *story
		taken  moves
		passed []string
	}{
		{"straight to done", nil, func() *story {
			s := atValidate()
			s.check("exit", nil, "pass", "")
			s.done()
			return s
		}, reached(toValid, finished), []string{"build", "plan", "review", "validate"}},
		{"two failed checks, each retried", nil, func() *story {
			s := atReview()
			run := s.ran()
			for range 2 {
				s.check("exit", run, "fail", "no")
				run = s.claim()
				s.end(run, "done")
			}
			return s
		}, reached(retried, retried), before},
		{"the last failed check parks", nil, func() *story {
			s := atReview()
			s.check("exit", s.ran(), "fail", "no")
			s.check("exit", s.ran(), "fail", "no")
			s.park(state.AwaitingHuman, engine.ReasonAttemptsExhausted)
			return s
		}, reached(retried, mv("review", "@human", "exhausted")), before},
		{"exhausted as failed, then rejected", failingBoard(), func() *story {
			s := atReview()
			s.check("exit", s.ran(), "fail", "no")
			s.park(state.Failed, engine.ReasonAttemptsExhausted)
			s.reject("build", "again")
			return s
		}, reached(mv("review", "@failed", "exhausted"), mv("@failed", "build", "reject")), []string{"plan"}},
		{"interrupted then resumed", nil, func() *story {
			s := atReview()
			run := s.claim()
			s.event(engineActor, event.Interrupted, run, event.InterruptedData{}, nil)
			s.claim()
			return s
		}, reached(mv("review", "review", "timeout")), before},
		{"a failed run then claimed", nil, func() *story {
			s := atReview()
			s.end(s.claim(), "failed")
			s.claim()
			return s
		}, reached(mv("review", "review", "timeout")), before},
		{"not_yet then claimed", nil, func() *story {
			s := atReview()
			s.end(s.claim(), "not_yet")
			s.claim()
			return s
		}, reached(), before},
		{"resumes exhausted", nil, func() *story {
			s := atReview()
			s.park(state.AwaitingHuman, engine.ReasonResumesExhausted)
			return s
		}, reached(mv("review", "@human", "exhausted")), before},
		{"rejected at the gate", nil, func() *story {
			s := newStory("plan")
			s.ran()
			s.enter("build")
			s.ran()
			s.park(state.AwaitingHuman, engine.ReasonGate)
			s.reject("build", "no")
			return s
		}, moves{created: 1, toBuild: 1, atGate: 1, mv("@human", "build", "gate_reject"): 1}, []string{"plan"}},
		{"the agent asks and is answered", nil, func() *story {
			s := atReview()
			s.end(s.claim(), "needs_human")
			s.approve()
			return s
		}, reached(mv("review", "@human", "exit_fail"), mv("@human", "review", "gate_approve")), before},
		{"a check asks for a person", nil, func() *story {
			s := atReview()
			s.check("exit", s.ran(), "needs_human", "look")
			return s
		}, reached(mv("review", "@human", "exit_fail")), before},
		{"validate fails, rejected back to review", nil, func() *story {
			s := atValidate()
			s.check("exit", nil, "fail", "red")
			s.park(state.AwaitingHuman, engine.ReasonAttemptsExhausted)
			s.reject("review", "red")
			return s
		}, reached(toValid, mv("validate", "@human", "exhausted"), mv("@human", "review", "reject")), before},
		{"done then reopened", nil, func() *story {
			s := atValidate()
			s.done()
			s.reject("review", "not really")
			return s
		}, reached(toValid, finished, mv("@done", "review", "reject")), []string{"build", "plan", "validate"}},
		{"stopped twice and taken", nil, func() *story {
			s := atReview()
			s.stop()
			s.stop()
			s.event(ana, event.Taken, nil, event.TakenData{Scope: "card"}, nil)
			return s
		}, reached(mv("review", "@human", "stopped")), before},
		{"moved", nil, func() *story {
			s := atReview()
			s.event(ana, event.Moved, nil, event.MovedData{From: "review", To: "plan"}, nil)
			return s
		}, reached(), []string{"build"}},
		{"cancelled", nil, func() *story {
			s := atReview()
			s.event(ana, event.Cancelled, nil, event.CancelledData{}, nil)
			return s
		}, reached(), before},
		{"a failed enter check", nil, func() *story {
			s := atReview()
			s.check("enter", nil, "fail", "red")
			return s
		}, reached(mv("review", "@human", "enter_fail")), before},
		{"no agent matched", nil, func() *story {
			s := atReview()
			s.park(state.AwaitingHuman, engine.ReasonNoAgentMatched)
			return s
		}, reached(mv("review", "@human", "enter_fail")), before},
		{"ignored records", nil, func() *story {
			s := atReview()
			s.check("exit", s.ran(), "fail", "no")
			epoch := s.card().Epoch
			s.claim()
			// A second claim of a used slot, a reject of another visit, and records the
			// fold refuses after the card is closed.
			run := "x"
			s.event(engineActor, event.Claimed, &run, event.ClaimedData{Slot: epoch + "-1"}, nil)
			s.event(ana, event.Rejected, nil, event.RejectedData{Epoch: "old", To: "plan"}, map[string]string{"reason": "r"})
			s.event(ana, event.Cancelled, nil, event.CancelledData{}, nil)
			s.done()
			s.enter("validate")
			s.park(state.AwaitingHuman, engine.ReasonGate)
			s.stop()
			return s
		}, reached(retried), before},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := c.board
			if b == nil {
				b = testBoard()
			}
			tr := graph.Follow(c.story().h)
			if !maps.Equal(tr.Taken, c.taken) {
				t.Errorf("taken\n got %v\nwant %v", tr.Taken, c.taken)
			}
			if got := slices.Sorted(maps.Keys(tr.Passed)); !slices.Equal(got, c.passed) {
				t.Errorf("passed %v, want %v", got, c.passed)
			}
			onBoard(t, b, tr)
		})
	}
	t.Run("empty history", func(t *testing.T) {
		tr := graph.Follow(eventlog.History{})
		if len(tr.Taken) != 0 || len(tr.Passed) != 0 || tr.Card.Step != "" {
			t.Errorf("%+v", tr)
		}
		graph.Mermaid(testBoard(), &tr)
		graph.Dot(testBoard(), &tr)
		graph.Text(testBoard(), &tr)
	})
}

var formats = []struct {
	ext  string
	draw func(*board.Board, *graph.Trail) []byte
}{{"mmd", graph.Mermaid}, {"dot", graph.Dot}, {"txt", graph.Text}}

func golden(t *testing.T, name string, b *board.Board, tr *graph.Trail) {
	t.Helper()
	for _, f := range formats {
		path := filepath.Join("testdata", name+"."+f.ext)
		got := f.draw(b, tr)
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
			t.Errorf("%s differs (after a change to .berimbau/board.toml or the drawing, run `go test ./internal/graph -update`):\n%s", path, got)
		}
	}
}

func repoBoard(t *testing.T) *board.Board {
	t.Helper()
	b, err := board.Load("../..")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGoldenBoard(t *testing.T) { golden(t, "board", repoBoard(t), nil) }

// TestGoldenWebshop draws a copy of the webshop board, a second and real one. Its
// agents and checks are not here, so it is decoded and not loaded.
func TestGoldenWebshop(t *testing.T) {
	b := &board.Board{}
	if _, err := toml.DecodeFile("testdata/webshop.toml", b); err != nil {
		t.Fatal(err)
	}
	golden(t, "webshop", b, nil)
}

func TestGoldenCard(t *testing.T) {
	b := repoBoard(t)
	s := newStory("plan")
	s.ran()
	s.enter("build")
	s.check("exit", s.ran(), "pass", "")
	s.enter("pr")
	s.check("exit", s.ran(), "pass", "")
	s.enter("review")
	s.check("exit", s.ran(), "fail", "no test for partial payment\nsecond line")
	s.claim()
	tr := graph.Follow(s.h)
	onBoard(t, b, tr)
	golden(t, "card", b, &tr)

	text := string(graph.Text(b, &tr))
	for _, want := range []string{"plan ✓ ─▸ build ✓ ─▸ pr ✓ ─▸ review ● ─▸ validate ─▸ merge ─▸ done", "↺ review ✗ 1/3: \"no test for partial payment\""} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if mmd := string(graph.Mermaid(b, &tr)); !strings.Contains(mmd, `s3 -.->|"✗ retry, up to 3x · 1x"| s3`) {
		t.Errorf("no retry edge taken once:\n%s", mmd)
	}
}

func TestMovesNotOnBoard(t *testing.T) {
	b := testBoard()
	tr := graph.Follow(atReview().h)
	b.Steps = slices.Delete(b.Steps, 2, 3) // review
	b.Steps[1].Next = "validate"
	for _, f := range formats {
		out := string(f.draw(b, &tr))
		prefix := map[string]string{"mmd": "  %% ", "dot": "  // ", "txt": ""}[f.ext]
		if want := "\n" + prefix + "not on this board: @human → review (gate_approve) 1x\n"; !strings.Contains(out, want) {
			t.Errorf("%s: no %q in\n%s", f.ext, want, out)
		}
	}
}

func fits(t *testing.T, out []byte) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		if n := utf8.RuneCountInString(line); n > 80 {
			t.Errorf("%d runes: %q", n, line)
		}
		if strings.ContainsFunc(line, unicode.IsControl) {
			t.Errorf("control bytes: %q", line)
		}
	}
}

func TestTextFits(t *testing.T) {
	long := func(i int) string { return strings.Repeat(string(rune('a'+i)), 30) }
	b := &board.Board{}
	for i := range 12 {
		b.Steps = append(b.Steps, board.Step{ID: long(i), Agents: []board.AgentEntry{{Name: "a"}}, Next: long(i + 1)})
	}
	b.Steps[11].Next = ""
	// The card's step is deep in a line, so the indent has to shrink.
	for _, at := range []int{0, 1, 11} {
		// A card is created at the first step; a move, which counts nothing, takes it there.
		s := newStory(long(0))
		if at > 0 {
			s.step = long(at)
			s.event(ana, event.Moved, nil, event.MovedData{From: long(0), To: long(at)}, nil)
		}
		s.check("exit", s.ran(), "fail", "\x1b[31mfirst "+strings.Repeat("very long ", 40)+"\x1b[0m\r\nsecond line")
		s.park(state.AwaitingHuman, strings.Repeat("reason", 30))
		tr := graph.Follow(s.h)
		onBoard(t, b, tr)
		out := graph.Text(b, &tr)
		fits(t, out)
		for _, want := range []string{`: "first very long`, "…\"", long(at) + " ●"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("no %q in\n%s", want, out)
			}
		}
		if strings.Contains(string(out), "second") || strings.Contains(string(out), "[31m") {
			t.Errorf("more than the first feedback line, or escape tails:\n%s", out)
		}
	}
}

func TestEscaping(t *testing.T) {
	b := &board.Board{Steps: []board.Step{
		{ID: "end", Gate: "human", Agents: []board.AgentEntry{{Name: `say "hi"`}}},
	}}
	mmd := string(graph.Mermaid(b, nil))
	for _, want := range []string{`s0["end<br/>say #quot;hi#quot;"]`, `s0 -->|"gate"| nhuman`, `nhuman -->|"approve"| ndone`} {
		if !strings.Contains(mmd, want) {
			t.Errorf("mermaid: no %q in\n%s", want, mmd)
		}
	}
	dot := string(graph.Dot(b, nil))
	for _, want := range []string{`"end" [label="end\nsay \"hi\""];`, `"end" -> "@human" [label="gate"];`} {
		if !strings.Contains(dot, want) {
			t.Errorf("dot: no %q in\n%s", want, dot)
		}
	}
}

func TestChecksOnlyReject(t *testing.T) {
	b := testBoard()
	s := atValidate()
	s.check("exit", nil, "fail", "red")
	s.park(state.AwaitingHuman, engine.ReasonAttemptsExhausted)
	tr := graph.Follow(s.h)
	onBoard(t, b, tr)
	out := graph.Text(b, &tr)
	fits(t, out)
	for _, want := range []string{"● awaiting_human: attempts_exhausted", "waits for you → reject --to review\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

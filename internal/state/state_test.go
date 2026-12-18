package state_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

const card = "01kbz7aaaaaaaaaaaaaaaaaaaa"

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// People write people kinds; the fixture's default author is none (a root write).
var (
	ana = event.Actor{Kind: event.ActorHuman, ID: "github:ana", Machine: "laptop", Checkout: "aa"}
	bob = event.Actor{Kind: event.ActorHuman, ID: "github:bob", Machine: "desktop", Checkout: "bb"}
)

// ev is the part of an event a test chooses; hist fills in the rest.
type ev struct {
	kind   event.Kind
	step   string
	run    string
	data   any
	text   map[string]string
	actor  event.Actor
	author string // the store's author; "" is a root write
}

// hist builds a card's history one record at a time.
type hist struct {
	gen      *ids.Gen
	h        eventlog.History
	head     string
	run      string // the last claimed run
	checkout string // the checkout claims are made from
}

func newHist() *hist {
	return &hist{gen: idstest.NewSeeded(idstest.NewFakeClock(t0), 1), h: eventlog.History{Card: card}}
}

func (b *hist) add(e ev) eventlog.Record {
	id := b.gen.New(b.head)
	if e.kind == event.CardCreated && b.head == "" {
		id = card
	}
	b.head = id
	raw, err := json.Marshal(e.data)
	if err != nil {
		panic(err)
	}
	if e.data == nil {
		raw = []byte("{}")
	}
	if e.step == "" {
		e.step = "plan"
	}
	if e.actor == (event.Actor{}) {
		e.actor = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop"}
		if e.kind.People() {
			e.actor = ana
		}
	}
	var run *string
	if e.run != "" {
		run = &e.run
	}
	r := eventlog.Record{Event: event.Event{
		ID: id, TS: stamp.Of(t0), Card: card, Kind: e.kind, Step: e.step, Run: run, Actor: e.actor,
		Engine: "0.1.0", Flow: "f0", Data: raw, Text: e.text,
	}, Path: "cards/" + card + "/events/" + id + ".md", Author: e.author}
	b.h.Records = append(b.h.Records, r)
	return r
}

func (b *hist) fold() state.Card { return state.Fold(b.h) }

func (b *hist) created() *hist {
	b.add(ev{kind: event.CardCreated, data: event.CardCreatedData{Step: "plan"},
		text: map[string]string{"title": "T", "body": "B"}})
	return b
}

func (b *hist) claim(resumeOf *string) *hist {
	c := b.fold()
	b.run = b.gen.New(b.head)
	e := claimedAt(c.NextSlot(), b.run, resumeOf)
	e.actor.Checkout = b.checkout
	b.add(e)
	return b
}

func claimedAt(slot, run string, resumeOf *string) ev {
	return ev{kind: event.Claimed, run: run, data: event.ClaimedData{Slot: slot, Agent: "coder", Entry: 1, Attempt: 1, ResumeOf: resumeOf},
		actor: event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "box"}}
}

func (b *hist) start() *hist {
	b.add(ev{kind: event.RunStarted, run: b.run, data: event.RunStartedData{Agent: "coder", PGID: 7}})
	return b
}

func (b *hist) resume() *hist {
	b.add(ev{kind: event.Resumed, run: b.run, data: event.RunStartedData{}})
	return b
}

func (b *hist) interrupt() *hist {
	b.add(ev{kind: event.Interrupted, run: b.run, data: event.InterruptedData{Reason: "launch_lost"}})
	return b
}

func (b *hist) running() *hist { return b.created().claim(nil).start() }

func (b *hist) end(outcome string) *hist {
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: outcome, ResumeHex: "7431"},
		text: map[string]string{"resume": "claude --resume t1"}})
	return b
}

// endWith ends the last claimed run with a summary; "" is a run that left none.
func (b *hist) endWith(outcome, summary string) *hist {
	var text map[string]string
	if summary != "" {
		text = map[string]string{"summary": summary}
	}
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: outcome}, text: text})
	return b
}

func (b *hist) atExit() *hist { return b.running().end("done") }

func (b *hist) then(e ev) *hist { b.add(e); return b }

func check(phase, outcome string, index int, forRun *string) ev {
	return ev{kind: event.CheckResult, data: event.CheckResultData{Phase: phase, ForRun: forRun,
		CheckRun: event.CheckRun{Check: "review", Index: index, Outcome: outcome}},
		text: map[string]string{"output": "fix X"}}
}

func moved(to string) ev {
	return ev{kind: event.Moved, step: to, data: event.MovedData{From: "plan", To: to}}
}

var (
	cancelled = ev{kind: event.Cancelled, data: event.CancelledData{}}
	stopped   = ev{kind: event.Stopped, data: event.StoppedData{}}
	done      = ev{kind: event.CardDone, data: event.CardDoneData{}}
)

func parked(status, reason string) ev {
	return ev{kind: event.Parked, data: event.ParkedData{Status: status, Reason: reason}, text: map[string]string{"detail": "why"}}
}

func strp(s string) *string { return &s }

// ignored reports whether after differs from before only by one more warning and the head,
// and by NewerEvent when the warning says the record is the first from a newer berimbau.
// Seen, the digest of the records folded, and Burned, the slot a refused claim used up,
// are not what a card does.
func ignored(before, after state.Card) bool {
	if len(after.Warnings) != len(before.Warnings)+1 || !strings.HasPrefix(after.Warnings[len(after.Warnings)-1], "ignored ") {
		return false
	}
	if before.NewerEvent == "" && strings.HasSuffix(after.Warnings[len(after.Warnings)-1], state.NewerMessage) {
		if after.NewerEvent != after.Head {
			return false
		}
		after.NewerEvent = ""
	}
	before.Warnings, after.Warnings, before.Head, after.Head = nil, nil, "", ""
	before.Seen, after.Seen, before.Burned, after.Burned = 0, 0, 0, 0
	return reflect.DeepEqual(before, after)
}

func is(t *testing.T, c state.Card, s state.Status, p state.Phase) {
	t.Helper()
	if c.Status != s || c.Phase != p {
		t.Errorf("card = %s/%s, want %s/%s", c.Status, c.Phase, s, p)
	}
}

type row struct {
	name  string
	setup func() *hist
	event func(b *hist, c state.Card) ev
	want  func(t *testing.T, b *hist, before, after state.Card) // nil: the guard ignores the event
}

var fixedEvent = func(e ev) func(*hist, state.Card) ev { return func(*hist, state.Card) ev { return e } }

var rows = []row{
	{"card_created first", newHist, fixedEvent(ev{kind: event.CardCreated, data: event.CardCreatedData{Step: "plan"},
		text: map[string]string{"title": "T", "body": "B"}}),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Step != "plan" || c.Epoch != card || c.Title != "T" || c.Body != "B" || c.FlowPin != "" || c.NextSlot() != card+"-1" {
				t.Errorf("card = %+v", c)
			}
		}},
	{"card_created again", func() *hist { return newHist().created() },
		fixedEvent(ev{kind: event.CardCreated, data: event.CardCreatedData{Step: "ship"}}), nil},

	{"step_entered", func() *hist { return newHist().atExit() },
		fixedEvent(ev{kind: event.StepEntered, step: "fix", data: event.StepEnteredData{From: "plan"}}),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Step != "fix" || c.Epoch != b.head || c.LastRun != nil || c.Launches != 0 {
				t.Errorf("card = %+v", c)
			}
		}},
	{"step_entered on a cancelled card", func() *hist { return newHist().created().then(cancelled) },
		fixedEvent(ev{kind: event.StepEntered, step: "fix", data: event.StepEnteredData{From: "plan"}}), nil},

	{"moved", func() *hist { return newHist().created().then(done) }, fixedEvent(moved("fix")),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Step != "fix" || c.Epoch != b.head {
				t.Errorf("card = %+v", c)
			}
		}},
	{"moved on a cancelled card", func() *hist { return newHist().created().then(cancelled) }, fixedEvent(moved("fix")), nil},

	{"claimed at the next slot", func() *hist { return newHist().created() },
		func(b *hist, c state.Card) ev { return claimedAt(c.NextSlot(), "01kbz8bbbbbbbbbbbbbbbbbbbb", nil) },
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Running, state.Claimed)
			want := state.Run{ID: "01kbz8bbbbbbbbbbbbbbbbbbbb", Agent: "coder", Machine: "box", Slot: card + "-1",
				Entry: 1, Attempt: 1, ClaimedAt: stamp.Of(t0)}
			if c.Launches != 1 || c.Active == nil || !reflect.DeepEqual(*c.Active, want) || !reflect.DeepEqual(c.Open, []state.Run{want}) {
				t.Errorf("Launches %d, Active %+v, Open %+v", c.Launches, c.Active, c.Open)
			}
			if c.NextSlot() != card+"-2" {
				t.Errorf("NextSlot = %s", c.NextSlot())
			}
		}},
	{"claimed from interrupted", func() *hist { return newHist().running().interrupt() },
		func(b *hist, c state.Card) ev { return claimedAt(c.NextSlot(), "01kbz8bbbbbbbbbbbbbbbbbbbb", nil) },
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Running, state.Claimed) }},
	{"claimed at a stale slot", func() *hist { return newHist().created() },
		func(b *hist, c state.Card) ev { return claimedAt(c.Epoch+"-2", "01kbz8bbbbbbbbbbbbbbbbbbbb", nil) }, nil},
	{"claimed while running", func() *hist { return newHist().running() },
		func(b *hist, c state.Card) ev { return claimedAt(c.NextSlot(), "01kbz8bbbbbbbbbbbbbbbbbbbb", nil) }, nil},
	{"claimed while awaiting a human", func() *hist { return newHist().running().end("needs_human") },
		func(b *hist, c state.Card) ev { return claimedAt(c.NextSlot(), "01kbz8bbbbbbbbbbbbbbbbbbbb", nil) }, nil},

	{"run_started for the active run", func() *hist { return newHist().created().claim(nil) },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.RunStarted, run: b.run, data: event.RunStartedData{Agent: "coder", PGID: 7}}
		},
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Running, state.Agent)
			if c.Active.Started == nil || c.Active.Started.PGID != 7 || c.Open[0].Started == nil {
				t.Errorf("Active %+v, Open %+v", c.Active, c.Open)
			}
		}},
	{"run_started for another run", func() *hist { return newHist().created().claim(nil) },
		fixedEvent(ev{kind: event.RunStarted, run: "01kbz8bbbbbbbbbbbbbbbbbbbb", data: event.RunStartedData{}}), nil},

	{"resumed for the active run", func() *hist { return newHist().created().claim(nil) },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.Resumed, run: b.run, data: event.RunStartedData{}}
		},
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Running, state.Agent)
			if c.Resumes != 1 || c.Active.Started == nil {
				t.Errorf("Resumes %d, Active %+v", c.Resumes, c.Active)
			}
		}},
	{"resumed for another run", func() *hist { return newHist().created().claim(nil) },
		fixedEvent(ev{kind: event.Resumed, run: "01kbz8bbbbbbbbbbbbbbbbbbbb", data: event.RunStartedData{}}), nil},

	{"interrupted for the active run", func() *hist { return newHist().running() },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.Interrupted, run: b.run, data: event.InterruptedData{Reason: "supervisor_dead", ResumeHex: "7431"},
				text: map[string]string{"resume": "hint"}}
		},
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Interrupted, state.Enter)
			if c.Active != nil || len(c.Open) != 0 || c.LastRun == nil || c.LastRun.ID != b.run ||
				c.LastRun.ResumeToken != "t1" || c.LastRun.ResumeHint != "hint" {
				t.Errorf("Active %+v, Open %+v, LastRun %+v", c.Active, c.Open, c.LastRun)
			}
		}},
	{"interrupted for another run", func() *hist { return newHist().running() },
		fixedEvent(ev{kind: event.Interrupted, run: "01kbz8bbbbbbbbbbbbbbbbbbbb", data: event.InterruptedData{}}), nil},

	{"run_ended for an orphan", func() *hist { return newHist().running().then(stopped) },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "stopped"}}
		},
		func(t *testing.T, _ *hist, before, c state.Card) {
			if len(before.Open) != 1 || len(c.Open) != 0 {
				t.Errorf("Open %+v → %+v, want the orphan closed", before.Open, c.Open)
			}
			before.Open, c.Open, before.Head, c.Head = nil, nil, "", ""
			before.Seen, c.Seen = 0, 0
			if !reflect.DeepEqual(before, c) {
				t.Errorf("closing an orphan changed more than Open:\n%+v\n%+v", before, c)
			}
		}},
	{"run_ended for a closed run", func() *hist { return newHist().running().end("not_yet") },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "done"}}
		}, nil},

	{"run_ended done", func() *hist { return newHist().running() }, endedActive("done"),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Running, state.Exit)
			if c.Active != nil || len(c.Open) != 0 || c.LastRun == nil || c.LastRun.ID != b.run || c.LastRun.Ended == nil ||
				c.LastRun.ResumeToken != "t1" || c.ExitPassed != nil {
				t.Errorf("Active %+v, Open %+v, LastRun %+v, ExitPassed %v", c.Active, c.Open, c.LastRun, c.ExitPassed)
			}
		}},
	{"run_ended not_yet", func() *hist { return newHist().running() }, endedActive("not_yet"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Attempts != 0 {
				t.Errorf("Attempts = %d", c.Attempts)
			}
		}},
	{"run_ended needs_human", func() *hist { return newHist().running() }, endedActive("needs_human"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.AwaitingHuman, state.Held)
			if c.Reason != "agent_needs_human" {
				t.Errorf("Reason = %q", c.Reason)
			}
		}},
	{"run_ended failed", func() *hist { return newHist().created().claim(nil).resume() }, endedActive("failed"), usedAttempt("failed")},
	{"run_ended timeout", func() *hist { return newHist().created().claim(nil).resume() }, endedActive("timeout"), usedAttempt("timeout")},

	{"enter check fails in phase enter", func() *hist { return newHist().created() }, fixedEvent(check("enter", "fail", 0, nil)),
		heldBy("enter_check_fail")},
	{"when check needs a human in phase enter", func() *hist { return newHist().created() }, fixedEvent(check("when", "needs_human", 0, nil)),
		heldBy("when_check_needs_human")},
	{"enter check fails outside phase enter", func() *hist { return newHist().running() }, fixedEvent(check("enter", "fail", 0, nil)), nil},

	{"exit check passes in phase exit", func() *hist { return newHist().atExit() },
		func(b *hist, _ state.Card) ev { return check("exit", "pass", 1, strp(b.run)) },
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Running, state.Exit)
			if !slices.Equal(c.ExitPassed, []int{1}) {
				t.Errorf("ExitPassed = %v", c.ExitPassed)
			}
		}},
	{"exit check passes in a checks-only step", func() *hist { return newHist().created() }, fixedEvent(check("exit", "pass", 0, nil)),
		func(t *testing.T, _ *hist, _, c state.Card) {
			if !slices.Equal(c.ExitPassed, []int{0}) {
				t.Errorf("ExitPassed = %v", c.ExitPassed)
			}
		}},
	{"exit check passes outside phase exit", func() *hist { return newHist().running() },
		func(b *hist, _ state.Card) ev { return check("exit", "pass", 0, strp(b.run)) }, nil},

	{"exit check fails in phase exit", func() *hist { return newHist().atExit() },
		func(b *hist, _ state.Card) ev { return check("exit", "fail", 0, strp(b.run)) },
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Attempts != 1 || c.Resumes != 0 || c.Feedback == nil ||
				*c.Feedback != (state.Feedback{From: b.head, Source: "check:review", Text: "fix X"}) {
				t.Errorf("Attempts %d, Resumes %d, Feedback %+v", c.Attempts, c.Resumes, c.Feedback)
			}
		}},
	{"exit check fails outside phase exit", func() *hist { return newHist().created().claim(nil) },
		func(b *hist, _ state.Card) ev { return check("exit", "fail", 0, strp(b.run)) }, nil},

	{"exit check needs a human in phase exit", func() *hist { return newHist().atExit() },
		func(b *hist, _ state.Card) ev { return check("exit", "needs_human", 0, strp(b.run)) },
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.AwaitingHuman, state.Held)
			if c.Feedback == nil || c.Feedback.From != b.head || c.Feedback.Text != "fix X" {
				t.Errorf("Feedback = %+v", c.Feedback)
			}
			if c.Reason != state.ReasonExitCheckNeedsHuman || c.Detail != "fix X" {
				t.Errorf("Reason %q, Detail %q", c.Reason, c.Detail)
			}
		}},
	{"exit check needs a human outside phase exit", func() *hist { return newHist().running() },
		func(b *hist, _ state.Card) ev { return check("exit", "needs_human", 0, strp(b.run)) }, nil},

	{"parked", func() *hist { return newHist().created() }, fixedEvent(parked("failed", "attempts_exhausted")),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Failed, state.Held)
			if c.Reason != "attempts_exhausted" || c.Detail != "why" {
				t.Errorf("Reason %q, Detail %q", c.Reason, c.Detail)
			}
		}},
	{"parked when closed", func() *hist { return newHist().created().then(done) }, fixedEvent(parked("failed", "gate")), nil},
	{"parked with a status the engine never parks in", func() *hist { return newHist().created() }, fixedEvent(parked("running", "gate")), nil},

	{"card_done", func() *hist { return newHist().atExit() }, fixedEvent(done),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Done, state.Closed) }},
	{"card_done when closed", func() *hist { return newHist().created().then(done) }, fixedEvent(done), nil},

	{"stopped", func() *hist { return newHist().running() }, fixedEvent(stopped),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Stopped, state.Held)
			if c.Active != nil || len(c.Open) != 1 || c.Open[0].ID != b.run {
				t.Errorf("Active %+v, Open %+v; the run stays open", c.Active, c.Open)
			}
		}},
	{"stopped when closed", func() *hist { return newHist().created().then(done) }, fixedEvent(stopped), nil},

	{"cancelled", func() *hist { return newHist().running() }, fixedEvent(cancelled),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Cancelled, state.Closed)
			if c.Active != nil || len(c.Open) != 1 {
				t.Errorf("Active %+v, Open %+v", c.Active, c.Open)
			}
		}},
	{"cancelled when done", func() *hist { return newHist().created().then(done) }, fixedEvent(cancelled),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Cancelled, state.Closed) }},
	{"any event on a cancelled card", func() *hist { return newHist().created().then(cancelled) }, fixedEvent(done), nil},
	{"run_ended on a cancelled card", func() *hist { return newHist().running().then(cancelled) },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "cancelled"}}
		},
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Cancelled, state.Closed)
			if len(c.Open) != 0 {
				t.Errorf("Open = %+v, want the run closed", c.Open)
			}
		}},

	{"reserved kind", func() *hist { return newHist().atExit() }, fixedEvent(ev{kind: event.CardEdited, data: map[string]any{"x": 1}}),
		func(t *testing.T, _ *hist, before, c state.Card) {
			before.Head, c.Head = "", ""
			before.Seen, c.Seen = 0, 0
			if !reflect.DeepEqual(before, c) {
				t.Errorf("a reserved kind changed the card:\n%+v\n%+v", before, c)
			}
		}},
	{"unknown kind", func() *hist { return newHist().created() }, fixedEvent(ev{kind: "from_the_future"}), nil},
}

func TestFoldUnknownKindMarksCardNewer(t *testing.T) {
	b := newHist().created()
	first := b.add(ev{kind: "from_the_future"})
	b.add(ev{kind: "from_further_still"})
	c := b.fold()
	if c.NewerEvent != first.ID {
		t.Errorf("NewerEvent = %q, want the first unknown record %s", c.NewerEvent, first.ID)
	}
	want := "ignored from_the_future " + first.ID + ": written by a newer berimbau: upgrade"
	if !slices.Contains(c.Warnings, want) {
		t.Errorf("warnings %q, want %q", c.Warnings, want)
	}
}

func TestFoldKnownKindsAreNotNewer(t *testing.T) {
	b := newHist().created()
	b.add(ev{kind: event.CardEdited, data: map[string]any{"x": 1}})
	b.add(ev{kind: event.FlowVersionSet})
	if c := b.fold(); c.NewerEvent != "" {
		t.Errorf("NewerEvent = %q, warnings %q", c.NewerEvent, c.Warnings)
	}
}

// TestFoldUnknownFieldIsIgnored records that a data field this fold does not know
// changes nothing and holds nothing.
func TestFoldUnknownFieldIsIgnored(t *testing.T) {
	fold := func(data any) state.Card {
		b := newHist().running()
		b.add(ev{kind: event.Stopped, data: data})
		return b.fold()
	}
	plain := fold(map[string]any{"run": nil})
	extra := fold(map[string]any{"run": nil, "from_the_future": true})
	if plain.Status != state.Stopped || !reflect.DeepEqual(plain, extra) {
		t.Errorf("an unknown field changed the fold:\n%+v\n%+v", plain, extra)
	}
}

func endedActive(outcome string) func(*hist, state.Card) ev {
	return func(b *hist, _ state.Card) ev {
		return ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: outcome, ResumeHex: "7431"}}
	}
}

func usedAttempt(outcome string) func(*testing.T, *hist, state.Card, state.Card) {
	return func(t *testing.T, _ *hist, before, c state.Card) {
		is(t, c, state.Idle, state.Enter)
		if before.Resumes == 0 || c.Attempts != before.Attempts+1 || c.Resumes != 0 || c.Detail != outcome {
			t.Errorf("Attempts %d→%d, Resumes %d, Detail %q", before.Attempts, c.Attempts, c.Resumes, c.Detail)
		}
	}
}

func heldBy(reason string) func(*testing.T, *hist, state.Card, state.Card) {
	return func(t *testing.T, b *hist, _, c state.Card) {
		is(t, c, state.AwaitingHuman, state.Held)
		if c.Reason != reason || c.Detail != "fix X" || c.Feedback == nil || c.Feedback.From != b.head || c.Feedback.Text != "fix X" {
			t.Errorf("Reason %q, Detail %q, Feedback %+v", c.Reason, c.Detail, c.Feedback)
		}
	}
}

// TestNeedsHumanDetail: the card's detail is the first line of the summary of the
// active run that ended needs_human, for as long as the card is held on it.
func TestNeedsHumanDetail(t *testing.T) {
	asked := func(summary string) *hist { return newHist().running().endWith("needs_human", summary) }
	then := func(b *hist, e func(*hist, state.Card) ev) *hist { return b.then(e(b, b.fold())) }
	for _, tc := range []struct {
		name           string
		b              *hist
		reason, detail string
	}{
		{"first line", asked("which database?\nmore"), state.ReasonAgentNeedsHuman, "which database?"},
		{"no summary", asked(""), state.ReasonAgentNeedsHuman, ""},
		{"blank lines, spaces and CRLF", asked("\n\n  q?  \r\nrest"), state.ReasonAgentNeedsHuman, "q?"},
		{"done", newHist().running().endWith("done", "did it"), "", ""},
		{"not_yet", newHist().running().endWith("not_yet", "CI pending"), "", ""},
		{"failed", newHist().running().endWith("failed", "broke"), "", "failed"},
		{"stopped then taken", then(asked("q?").then(stopped), take(ana, "ana", "card")), state.ReasonAgentNeedsHuman, "q?"},
		{"approved", then(asked("q?"), approve(ana, "ana")), "", ""},
		{"rejected", then(asked("q?"), reject(ana, "ana", "use X")), "", ""},
		{"asked again", then(asked("old?"), reject(ana, "ana", "use X")).claim(nil).start().endWith("needs_human", "new?"),
			state.ReasonAgentNeedsHuman, "new?"},
		{"a run that is not active", asked("q?").then(ev{kind: event.RunEnded, run: otherID,
			data: event.RunEndedData{Outcome: "needs_human"}, text: map[string]string{"summary": "other?"}}),
			state.ReasonAgentNeedsHuman, "q?"},
		{"the run a stop took away", stopRun(newHist().running()).endWith("needs_human", "late?"), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if c := tc.b.fold(); c.Reason != tc.reason || c.Detail != tc.detail {
				t.Errorf("Reason %q, Detail %q; want %q, %q (warnings %q)", c.Reason, c.Detail, tc.reason, tc.detail, c.Warnings)
			}
		})
	}
}

func TestFoldTable(t *testing.T) {
	for _, r := range slices.Concat(rows, peopleRows) {
		t.Run(r.name, func(t *testing.T) {
			b := r.setup()
			before := b.fold()
			b.add(r.event(b, before))
			after := b.fold()
			if after.Head != b.head {
				t.Errorf("Head = %s, want the last record %s", after.Head, b.head)
			}
			if r.want == nil {
				if !ignored(before, after) {
					t.Errorf("want the event ignored with only a warning:\n%+v\n%+v", before, after)
				}
				return
			}
			if len(after.Warnings) != len(before.Warnings) {
				t.Errorf("warnings %q", after.Warnings)
			}
			r.want(t, b, before, after)
		})
	}
}

// A tampered page and a human actor who is not the author only warn, on a kind any
// writer may write. A people kind from such an actor is ignored (TestPeopleKindAuthorRule).
// TestReplayAcceptedOnly: the callback sees the records no guard refused, with the card
// around each, and Replay returns Fold's card.
func TestReplayAcceptedOnly(t *testing.T) {
	b := newHist().created().claim(nil).start().claim(nil)
	var seen []string
	var steps []state.Status
	c := state.Replay(b.h, func(before, after state.Card, r eventlog.Record) {
		seen = append(seen, string(r.Kind))
		steps = append(steps, before.Status, after.Status)
		if after.Head != r.ID {
			t.Errorf("%s: after.Head %s is not the record %s", r.Kind, after.Head, r.ID)
		}
	})
	if want := []string{"card_created", "claimed", "run_started"}; !slices.Equal(seen, want) {
		t.Errorf("accepted %v, want %v", seen, want)
	}
	if want := []state.Status{"", state.Idle, state.Idle, state.Running, state.Running, state.Running}; !slices.Equal(steps, want) {
		t.Errorf("statuses %q, want %q", steps, want)
	}
	if !reflect.DeepEqual(c, state.Fold(b.h)) {
		t.Errorf("Replay %+v is not Fold %+v", c, state.Fold(b.h))
	}
	if len(c.Warnings) != 1 {
		t.Errorf("warnings %v, want the refused claim", c.Warnings)
	}
}

func TestTamperedAndForeignAuthorWarn(t *testing.T) {
	b := newHist()
	r := b.add(ev{kind: event.CardCreated, data: event.CardCreatedData{Step: "plan"}, text: map[string]string{"title": "T"},
		actor: event.Actor{Kind: event.ActorHuman, ID: "mallory", Machine: "pc"}})
	b.h.Records[0].Tampered, b.h.Records[0].Author = true, "alice"
	c := b.fold()
	if len(c.Warnings) != 2 || !strings.Contains(c.Warnings[0], "more than one version") ||
		!strings.Contains(c.Warnings[1], r.ID) || !strings.Contains(c.Warnings[1], "is not the author") {
		t.Errorf("warnings %q, want one for the tampered record and one for the author", c.Warnings)
	}
	is(t, c, state.Idle, state.Enter)
}

func TestUnrecoverableSkipParksAnOpenCard(t *testing.T) {
	skip := eventlog.Skip{Path: "cards/" + card + "/events/x.md", Why: eventlog.TamperedUnrecoverable}
	unknown := eventlog.Skip{Path: "cards/" + card + "/notes.md", Why: eventlog.UnknownLayout}
	held := state.Place{Status: state.AwaitingHuman, Phase: state.Held, Reason: state.ReasonLogTampered, Detail: skip.Path}
	agent := state.Place{Status: state.Running, Phase: state.Agent}
	for _, tc := range []struct {
		name  string
		b     *hist
		skips []eventlog.Skip
		want  state.Place
	}{
		{"open, tampered", newHist().running(), []eventlog.Skip{skip}, held},
		{"open, unknown layout", newHist().running(), []eventlog.Skip{unknown}, agent},
		{"open, both", newHist().running(), []eventlog.Skip{skip, unknown}, held},
		{"done, tampered", newHist().created().then(done), []eventlog.Skip{skip},
			state.Place{Status: state.Done, Phase: state.Closed}},
		{"cancelled, tampered", newHist().created().then(cancelled), []eventlog.Skip{skip},
			state.Place{Status: state.Cancelled, Phase: state.Closed}},
		{"no skips", newHist().running(), nil, agent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.b.h.Skipped = tc.skips
			c := tc.b.fold()
			if got := (state.Place{Status: c.Status, Phase: c.Phase, Reason: c.Reason, Detail: c.Detail}); got != tc.want {
				t.Errorf("card = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAttemptsCountOnlyFailures(t *testing.T) {
	attempts := func(b *hist, want int, after string) {
		t.Helper()
		if c := b.fold(); c.Attempts != want || len(c.Warnings) != 0 {
			t.Errorf("Attempts = %d after %s, want %d (warnings %q)", c.Attempts, after, want, c.Warnings)
		}
	}
	b := newHist().running().end("not_yet")
	attempts(b, 0, "75")
	b.claim(nil).start().interrupt()
	attempts(b, 0, "an interruption")
	first := b.run
	b.claim(&first).resume().end("needs_human")
	attempts(b, 0, "76")

	b = newHist().running().end("failed")
	attempts(b, 1, "a failure")
	b.claim(nil).start().then(stopped)
	attempts(b, 1, "stop")
	b.then(cancelled)
	attempts(b, 1, "cancel")

	b = newHist().running().end("failed")
	b.claim(nil).start().end("timeout")
	b.claim(nil).start().end("done")
	b.add(check("exit", "fail", 0, strp(b.run)))
	attempts(b, 3, "failed, timeout and an exit failure")
	b.then(moved("fix"))
	attempts(b, 0, "move")
}

func TestResumesResetPerAttempt(t *testing.T) {
	b := newHist().running().interrupt()
	first := b.run
	b.claim(&first)
	b.add(ev{kind: event.Resumed, run: b.run, data: event.RunStartedData{ResumeOf: &first}})
	c := b.fold()
	if c.Resumes != 1 || c.Active.ResumeOf == nil || *c.Active.ResumeOf != first {
		t.Fatalf("Resumes %d, Active %+v", c.Resumes, c.Active)
	}
	b.end("failed")
	if c := b.fold(); c.Resumes != 0 || c.Attempts != 1 {
		t.Errorf("after a failed attempt: Resumes %d, Attempts %d; want 0, 1", c.Resumes, c.Attempts)
	}
}

func TestEpochResetLeavesOrphansOpen(t *testing.T) {
	b := newHist().atExit()
	b.add(check("exit", "pass", 0, strp(b.run)))
	b.add(check("exit", "fail", 1, strp(b.run)))
	b.claim(nil).start()
	orphan := b.run
	before := b.fold()
	if before.Feedback == nil || before.LastRun == nil || before.Active == nil || before.Attempts != 1 || before.Launches != 2 {
		t.Fatalf("setup = %+v", before)
	}
	b.then(moved("fix"))
	c := b.fold()
	if c.Feedback != nil || c.ExitPassed != nil || c.LastRun != nil || c.Active != nil ||
		c.Attempts != 0 || c.Launches != 0 || c.Resumes != 0 || c.Epoch != b.head {
		t.Errorf("after move: %+v", c)
	}
	if len(c.Open) != 1 || c.Open[0].ID != orphan {
		t.Errorf("Open = %+v, want the orphan %s", c.Open, orphan)
	}
}

func TestAgentFailureKeepsEarlierFeedback(t *testing.T) {
	b := newHist().atExit()
	b.add(check("exit", "fail", 0, strp(b.run)))
	from := b.head
	b.claim(nil).start().end("failed")
	if c := b.fold(); c.Feedback == nil || c.Feedback.From != from {
		t.Errorf("Feedback = %+v, want the check failure %s", c.Feedback, from)
	}
}

func TestRunEndedCardTextBecomesTheBodyOnlyOnDone(t *testing.T) {
	for _, outcome := range []string{"done", "not_yet", "needs_human", "failed", "timeout"} {
		b := newHist().running()
		b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: outcome},
			text: map[string]string{"summary": "S", "card": "TASK: do X"}})
		want := "B"
		if outcome == "done" {
			want = "TASK: do X"
		}
		if got := b.fold().Body; got != want {
			t.Errorf("run_ended{%s} with card text: Body = %q, want %q", outcome, got, want)
		}
	}
	if got := newHist().atExit().fold().Body; got != "B" {
		t.Errorf("run_ended{done} without card text (an old page): Body = %q, want B", got)
	}

	// A stop closes the run as an orphan: its done-looking text does not reach the card.
	b := newHist().running()
	run := b.run
	b.then(ev{kind: event.Stopped, data: event.StoppedData{Run: &run}})
	b.add(ev{kind: event.RunEnded, run: run, data: event.RunEndedData{Outcome: "done"}, text: map[string]string{"card": "TASK"}})
	if c := b.fold(); c.Body != "B" || len(c.Open) != 0 {
		t.Errorf("orphan run_ended with card text: Body = %q, open %d", c.Body, len(c.Open))
	}
}

// BenchmarkFoldAttempts folds a card through two attempts, each claimed, run and judged.
func BenchmarkFoldAttempts(b *testing.B) {
	h := newHist().atExit()
	h.add(check("exit", "pass", 0, strp(h.run)))
	h.add(check("exit", "fail", 1, strp(h.run)))
	h.claim(nil).start().end("done")
	h.add(check("exit", "pass", 0, strp(h.run)))
	b.ReportAllocs()
	for b.Loop() {
		state.Fold(h.h)
	}
}

func TestNewRunStartsWithNoExitCheckPassed(t *testing.T) {
	// attemptOne: run 1 done, exit check 0 passes, exit check 1 fails: idle, attempt used.
	attemptOne := func() *hist {
		b := newHist().atExit()
		b.add(check("exit", "pass", 0, strp(b.run)))
		b.add(check("exit", "fail", 1, strp(b.run)))
		return b
	}
	tests := []struct {
		name string
		run  func(t *testing.T) *hist
		want []int
	}{
		{"claim of the next attempt, then needs_human", func(t *testing.T) *hist {
			b := attemptOne()
			if c := b.fold(); !slices.Equal(c.ExitPassed, []int{0}) {
				t.Fatalf("after the failed check ExitPassed = %v, want [0]", c.ExitPassed)
			}
			b.claim(nil)
			if c := b.fold(); c.ExitPassed != nil {
				t.Errorf("after the claim ExitPassed = %v", c.ExitPassed)
			}
			return b.start().end("needs_human")
		}, nil},
		{"approved needs_human run", func(t *testing.T) *hist {
			b := attemptOne().claim(nil).start().end("needs_human")
			b.add(approve(ana, "ana")(b, b.fold()))
			if c := b.fold(); c.Status != state.Running || c.Phase != state.Exit {
				t.Fatalf("after ok the card is %s/%s, want running/exit", c.Status, c.Phase)
			}
			return b
		}, nil},
		{"checks-only step keeps epoch passes", func(t *testing.T) *hist {
			b := newHist().created()
			b.add(check("exit", "pass", 0, nil))
			b.add(check("exit", "pass", 1, nil))
			return b
		}, []int{0, 1}},
		{"resumed run of the same attempt", func(t *testing.T) *hist {
			b := attemptOne()
			first := b.run
			return b.claim(&first)
		}, nil},
		{"pass for run one is not credited to run two", func(t *testing.T) *hist {
			b := attemptOne().claim(nil).start().end("done")
			b.add(check("exit", "pass", 1, strp(b.run)))
			return b
		}, []int{1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.run(t).fold()
			if !slices.Equal(c.ExitPassed, tt.want) {
				t.Errorf("ExitPassed = %v, want %v", c.ExitPassed, tt.want)
			}
		})
	}
}

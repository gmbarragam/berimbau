package state_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

const (
	tree    = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	otherID = "01kbz7zzzzzzzzzzzzzzzzzzzz"
)

var (
	carol  = event.Actor{Kind: event.ActorHuman, ID: "github:carol", Machine: "pc", Checkout: "cc"}
	robot  = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop", Checkout: "aa"}
	reason = map[string]string{"reason": "use X"}
)

// ownedBy is a new card whose plan step belongs to owner ("" = nobody).
func ownedBy(owner string) *hist {
	b := newHist()
	b.add(ev{kind: event.CardCreated, data: event.CardCreatedData{Step: "plan", StepOwner: owner},
		text: map[string]string{"title": "T"}})
	return b
}

// atGate runs the step's agent to done, leaving a fingerprint, and parks at the gate.
func (b *hist) atGate() *hist {
	b.claim(nil).start()
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "done", FingerprintHex: "6670"}})
	b.add(parked("awaiting_human", "gate"))
	return b
}

func (b *hist) in(checkout string) *hist { b.checkout = checkout; return b }

func approve(by event.Actor, author string) func(*hist, state.Card) ev {
	return func(b *hist, c state.Card) ev {
		return ev{kind: event.Approved, actor: by, author: author, text: map[string]string{"note": "lgtm"},
			data: event.ApprovedData{Epoch: c.Epoch, Run: strp(b.run), FingerprintHex: "6670"}}
	}
}

func reject(by event.Actor, author, why string) func(*hist, state.Card) ev {
	return func(_ *hist, c state.Card) ev {
		return ev{kind: event.Rejected, actor: by, author: author, text: map[string]string{"reason": why},
			data: event.RejectedData{Epoch: c.Epoch, From: c.Step, To: "fix", StepOwner: "github:bob"}}
	}
}

func assign(by event.Actor, author, to, scope string) func(*hist, state.Card) ev {
	return func(_ *hist, c state.Card) ev {
		return ev{kind: event.Assigned, actor: by, author: author, data: event.AssignedData{To: to, Scope: scope, Epoch: c.Epoch}}
	}
}

func take(by event.Actor, author, scope string) func(*hist, state.Card) ev {
	return func(_ *hist, c state.Card) ev {
		return ev{kind: event.Taken, actor: by, author: author, data: event.TakenData{Scope: scope, Flow: tree, Epoch: c.Epoch}}
	}
}

func stopRun(b *hist) *hist {
	b.add(ev{kind: event.Stopped, run: b.run, data: event.StoppedData{Run: strp(b.run)}, text: reason})
	return b
}

func (b *hist) orphanEnded(resumeHex string) *hist {
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "stopped", ResumeHex: resumeHex},
		text: map[string]string{"resume": "claude --resume t1"}})
	return b
}

// approvedAtPlan is a card nobody owns whose plan gate ana approved and whose visit
// has an assignee.
func approvedAtPlan() *hist {
	b := newHist().created().atGate()
	b.add(approve(ana, "ana")(b, b.fold()))
	b.add(assign(ana, "ana", "github:dave", "step")(b, b.fold()))
	return b
}

var peopleRows = []row{
	{"card_created records the step owner", newHist, fixedEvent(ev{kind: event.CardCreated,
		data: event.CardCreatedData{Step: "plan", StepOwner: "github:ana"}, text: map[string]string{"title": "T"}}),
		func(t *testing.T, _ *hist, _, c state.Card) {
			if c.StepOwner != "github:ana" || c.EffectiveOwner() != "github:ana" || c.FlowPin != "" || c.Consent != nil {
				t.Errorf("card = %+v", c)
			}
		}},

	{"step_entered records the step owner and keeps the approvals of the step left", approvedAtPlan,
		fixedEvent(ev{kind: event.StepEntered, step: "fix", data: event.StepEnteredData{From: "plan", StepOwner: "github:bob"}}),
		func(t *testing.T, b *hist, before, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if before.StepAssignee == "" || !before.GateApproved {
				t.Fatalf("setup = %+v", before)
			}
			if c.StepOwner != "github:bob" || c.StepAssignee != "" || c.GateApproved || c.Epoch != b.head ||
				!reflect.DeepEqual(c.Approvals, before.Approvals) {
				t.Errorf("StepOwner %q, StepAssignee %q, GateApproved %v, Approvals %+v", c.StepOwner, c.StepAssignee,
					c.GateApproved, c.Approvals)
			}
		}},

	{"moved records the step owner and drops the approvals of the step left", approvedAtPlan,
		fixedEvent(ev{kind: event.Moved, step: "fix", data: event.MovedData{From: "plan", To: "fix", StepOwner: "github:bob"}}),
		func(t *testing.T, _ *hist, before, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if len(before.Approvals) != 1 || len(c.Approvals) != 0 || c.StepOwner != "github:bob" || c.StepAssignee != "" {
				t.Errorf("Approvals %d → %d, StepOwner %q, StepAssignee %q", len(before.Approvals), len(c.Approvals),
					c.StepOwner, c.StepAssignee)
			}
		}},
	{"bob's moved out of ana's gate", func() *hist { return ownedBy("github:ana").atGate() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: bob, author: "bob", data: event.MovedData{From: "plan", To: "fix"}}), nil},
	{"moved with no author out of ana's gate", func() *hist { return ownedBy("github:ana").atGate() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: ana, data: event.MovedData{From: "plan", To: "fix"}}), nil},
	{"ana's moved out of her gate", func() *hist { return ownedBy("github:ana").atGate() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: ana, author: "ana", data: event.MovedData{From: "plan", To: "fix"}}),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},
	{"bob's moved out of a gate nobody owns", func() *hist { return ownedBy("").atGate() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: bob, author: "bob", data: event.MovedData{From: "plan", To: "fix"}}),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},
	{"bob's moved of ana's card away from its gate", func() *hist { return ownedBy("github:ana").claim(nil).start().end("done") },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: bob, author: "bob", data: event.MovedData{From: "plan", To: "fix"}}),
		func(t *testing.T, _ *hist, _, c state.Card) {
			if c.Step != "fix" {
				t.Errorf("step %s: a move bypasses everything but an owned gate", c.Step)
			}
		}},
	{"moved by the engine", func() *hist { return newHist().created() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: robot, data: event.MovedData{From: "plan", To: "fix"}}), nil},
	{"moved whose actor is not its author", func() *hist { return newHist().created() },
		fixedEvent(ev{kind: event.Moved, step: "fix", actor: ana, author: "bob", data: event.MovedData{From: "plan", To: "fix"}}), nil},
	{"stopped whose actor is not its author", func() *hist { return newHist().running() },
		fixedEvent(ev{kind: event.Stopped, actor: ana, author: "bob", data: event.StoppedData{}}), nil},
	{"cancelled by the engine", func() *hist { return newHist().running() },
		fixedEvent(ev{kind: event.Cancelled, actor: robot, data: event.CancelledData{}}), nil},

	{"taken", func() *hist { return newHist().created() }, take(ana, "ana", "card"),
		func(t *testing.T, b *hist, before, c state.Card) {
			want := state.Consent{Event: b.head, By: "github:ana", Machine: "laptop", Checkout: "aa", Scope: "card", Epoch: card}
			if c.Consent == nil || *c.Consent != want || c.FlowPin != tree {
				t.Errorf("Consent %+v, FlowPin %q", c.Consent, c.FlowPin)
			}
			c.Consent, c.FlowPin, c.Head, before.Head = nil, "", "", ""
			c.Seen, before.Seen = 0, 0
			if !reflect.DeepEqual(before, c) {
				t.Errorf("taken an idle card changed more than the consent:\n%+v\n%+v", before, c)
			}
		}},
	{"taken on a done card", func() *hist { return newHist().created().then(done) }, take(ana, "ana", "card"), nil},
	{"taken while another checkout's run is active", func() *hist { return newHist().in("bb").running() }, take(ana, "ana", "card"), nil},
	{"taken while this checkout's run is active", func() *hist { return newHist().in("aa").running() }, take(ana, "ana", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.Running, state.Agent)
			if c.Consent == nil || c.Active == nil {
				t.Errorf("Consent %+v, Active %+v", c.Consent, c.Active)
			}
		}},
	{"taken by the engine", func() *hist { return newHist().created() }, take(robot, "", "card"), nil},
	{"taken whose actor is not its author", func() *hist { return newHist().created() }, take(ana, "bob", "card"), nil},

	{"stopped records what it interrupted", func() *hist { return newHist().running() },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.Stopped, run: b.run, data: event.StoppedData{Run: strp(b.run)}}
		},
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Stopped, state.Held)
			if c.StoppedRun != b.run || c.StoppedFrom == nil || *c.StoppedFrom != (state.Place{Status: state.Running, Phase: state.Agent}) {
				t.Errorf("StoppedRun %q, StoppedFrom %+v", c.StoppedRun, c.StoppedFrom)
			}
		}},
	{"stopped again keeps what the first stop interrupted", func() *hist { return stopRun(newHist().running()) },
		fixedEvent(stopped),
		func(t *testing.T, b *hist, before, c state.Card) {
			if !reflect.DeepEqual(c.StoppedFrom, before.StoppedFrom) || c.StoppedRun != before.StoppedRun || before.StoppedRun == "" {
				t.Errorf("StoppedFrom %+v → %+v, StoppedRun %q → %q", before.StoppedFrom, c.StoppedFrom, before.StoppedRun, c.StoppedRun)
			}
		}},
	{"run_ended for the run a stop took away", func() *hist { return stopRun(newHist().running()) },
		func(b *hist, _ state.Card) ev {
			return ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "stopped", ResumeHex: "7431"},
				text: map[string]string{"resume": "claude --resume t1"}}
		},
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Stopped, state.Held)
			if len(c.Open) != 0 || c.LastRun == nil || c.LastRun.ID != b.run || c.LastRun.ResumeToken != "t1" ||
				c.LastRun.ResumeHint != "claude --resume t1" || c.LastRun.Ended == nil {
				t.Errorf("Open %+v, LastRun %+v", c.Open, c.LastRun)
			}
		}},

	{"taken after a stop at a gate", func() *hist { return newHist().created().atGate().then(stopped) }, take(ana, "ana", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			is(t, c, state.AwaitingHuman, state.Held)
			if c.Reason != state.ReasonGate || c.StoppedFrom != nil || c.StoppedRun != "" {
				t.Errorf("Reason %q, StoppedFrom %+v", c.Reason, c.StoppedFrom)
			}
		}},
	{"taken after a stop during a run, in the run's checkout",
		func() *hist { return stopRun(newHist().in("aa").running()).orphanEnded("7431") }, take(ana, "ana", "card"),
		func(t *testing.T, b *hist, before, c state.Card) {
			is(t, c, state.Interrupted, state.Enter)
			if c.LastRun == nil || c.LastRun.ID != b.run || c.LastRun.ResumeToken != "t1" || c.Attempts != before.Attempts || c.Resumes != 0 {
				t.Errorf("LastRun %+v, Attempts %d, Resumes %d", c.LastRun, c.Attempts, c.Resumes)
			}
		}},
	{"taken after a stop during a run, from another checkout",
		func() *hist { return stopRun(newHist().in("aa").running()).orphanEnded("7431") }, take(bob, "bob", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},
	{"taken after a stop during a run that left no resume token",
		func() *hist { return stopRun(newHist().in("aa").running()).orphanEnded("") }, take(ana, "ana", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},
	{"taken after a stop whose run has not ended", func() *hist { return stopRun(newHist().in("aa").running()) },
		take(ana, "ana", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},

	{"taken from another checkout at running/exit",
		func() *hist {
			b := newHist().in("aa").running().end("failed")
			b.claim(nil).start().end("done")
			b.add(check("exit", "pass", 0, strp(b.run)))
			return b
		}, take(bob, "bob", "card"),
		func(t *testing.T, _ *hist, before, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if before.Attempts != 1 || c.Attempts != 1 || c.Epoch != before.Epoch || c.ExitPassed != nil || c.Resumes != 0 {
				t.Errorf("Attempts %d → %d, Epoch %s → %s, ExitPassed %v", before.Attempts, c.Attempts, before.Epoch, c.Epoch, c.ExitPassed)
			}
		}},
	{"taken from the run's checkout at running/exit", func() *hist { return newHist().in("aa").atExit() }, take(ana, "ana", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Running, state.Exit) }},
	{"taken from another checkout when interrupted", func() *hist { return newHist().in("aa").running().interrupt() },
		take(bob, "bob", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},

	{"approved at ana's gate by ana", func() *hist { return ownedBy("github:ana").atGate() }, approve(ana, "ana"),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Running, state.Exit)
			want := []state.Approval{{Event: b.head, Step: "plan", By: "github:ana", Epoch: card, At: stamp.Of(t0), Run: strp(b.run),
				FingerprintHex: "6670"}}
			if !c.GateApproved || !reflect.DeepEqual(c.Approvals, want) {
				t.Errorf("GateApproved %v, Approvals %+v", c.GateApproved, c.Approvals)
			}
		}},
	{"bob's approved at ana's gate", func() *hist { return ownedBy("github:ana").atGate() }, approve(bob, "bob"), nil},
	{"bob's approved at ana's gate, its actor claiming ana", func() *hist { return ownedBy("github:ana").atGate() },
		approve(ana, "bob"), nil},
	{"approved with no author at an owned gate", func() *hist { return ownedBy("github:ana").atGate() }, approve(ana, ""), nil},
	{"approved with no author at a gate nobody owns", func() *hist { return ownedBy("").atGate() }, approve(ana, ""),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Running, state.Exit) }},
	{"approved for another visit", func() *hist { return ownedBy("").atGate() },
		func(b *hist, c state.Card) ev { c.Epoch = otherID; return approve(ana, "ana")(b, c) }, nil},
	{"approved away from a gate", func() *hist { return newHist().running() }, approve(ana, "ana"), nil},
	{"approved at another hold", func() *hist { return newHist().created().then(parked("awaiting_human", "attempts_exhausted")) },
		approve(ana, "ana"), nil},
	{"approved when failed", func() *hist { return newHist().created().then(parked("failed", "attempts_exhausted")) },
		approve(ana, "ana"), nil},
	{"approved when the agent needs a person", func() *hist { return ownedBy("github:ana").running().end("needs_human") },
		approve(ana, "ana"),
		func(t *testing.T, b *hist, before, c state.Card) {
			is(t, c, state.Running, state.Exit)
			if before.Reason != "agent_needs_human" || c.GateApproved || len(c.Approvals) != 1 || c.Approvals[0].Run == nil ||
				*c.Approvals[0].Run != b.run || c.LastRun == nil || c.Epoch != before.Epoch {
				t.Errorf("before %q; GateApproved %v, Approvals %+v, LastRun %+v", before.Reason, c.GateApproved, c.Approvals, c.LastRun)
			}
		}},
	{"bob's approved when the agent needs ana", func() *hist { return ownedBy("github:ana").running().end("needs_human") },
		approve(bob, "bob"), nil},
	{"approved for another visit when the agent needs a person", func() *hist { return newHist().running().end("needs_human") },
		func(b *hist, c state.Card) ev { c.Epoch = otherID; return approve(ana, "ana")(b, c) }, nil},
	{"approved by the engine", func() *hist { return ownedBy("").atGate() }, approve(robot, ""), nil},
	{"approved with a fingerprint that is not hex", func() *hist { return ownedBy("").atGate() },
		func(b *hist, c state.Card) ev {
			e := approve(ana, "ana")(b, c)
			d := e.data.(event.ApprovedData)
			d.FingerprintHex = "fp"
			e.data = d
			return e
		}, nil},

	{"rejected at ana's gate by ana", func() *hist { return ownedBy("github:ana").atGate() }, reject(ana, "ana", "use X"),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Step != "fix" || c.StepOwner != "github:bob" || c.Epoch != b.head || c.Attempts != 0 || c.LastRun != nil ||
				c.Feedback == nil || *c.Feedback != (state.Feedback{From: b.head, Source: "reject", Text: "use X"}) {
				t.Errorf("card = %+v, Feedback %+v", c, c.Feedback)
			}
		}},
	{"rejected when failed", func() *hist { return newHist().created().then(parked("failed", "attempts_exhausted")) },
		reject(ana, "ana", "use X"),
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Idle, state.Enter) }},
	{"rejected while stopped", func() *hist { return stopRun(newHist().running()) }, reject(ana, "ana", "use X"), nil},
	{"rejected while running with no reason", func() *hist { return newHist().running() }, reject(ana, "ana", " "), nil},
	{"rejected while running for another visit", func() *hist { return newHist().running() },
		func(b *hist, c state.Card) ev { c.Epoch = otherID; return reject(ana, "ana", "use X")(b, c) }, nil},
	{"rejected with no reason", func() *hist { return newHist().created().atGate() }, reject(ana, "ana", "  "), nil},
	{"rejected for another visit", func() *hist { return newHist().created().atGate() },
		func(b *hist, c state.Card) ev { c.Epoch = otherID; return reject(ana, "ana", "use X")(b, c) }, nil},
	{"bob's rejected at ana's gate", func() *hist { return ownedBy("github:ana").atGate() }, reject(bob, "bob", "use X"), nil},

	{"rejected when done", func() *hist { return newHist().created().then(done) }, reject(ana, "ana", "use X"),
		func(t *testing.T, b *hist, _, c state.Card) {
			is(t, c, state.Idle, state.Enter)
			if c.Step != "fix" || c.Epoch != b.head || c.Feedback == nil || c.Feedback.Text != "use X" ||
				!slices.Equal(c.Visited, []string{"plan", "fix"}) {
				t.Errorf("card = %+v, Feedback %+v", c, c.Feedback)
			}
		}},
	{"rejected when done, then it ticks on: claimed", func() *hist {
		b := newHist().created().then(done)
		b.add(reject(ana, "ana", "use X")(b, b.fold()))
		return b
	}, func(b *hist, c state.Card) ev { return claimedAt(c.NextSlot(), b.gen.New(b.head), nil) },
		func(t *testing.T, _ *hist, _, c state.Card) { is(t, c, state.Running, state.Claimed) }},
	{"bob's rejected of ana's done card", func() *hist { return ownedBy("github:ana").then(done) }, reject(bob, "bob", "use X"), nil},
	{"rejected when cancelled", func() *hist { return newHist().created().then(cancelled) }, reject(ana, "ana", "use X"), nil},

	{"assigned the card", func() *hist { return newHist().created() }, assign(ana, "ana", "github:bob", "card"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			if c.Owner != "github:bob" || c.EffectiveOwner() != "github:bob" {
				t.Errorf("Owner %q", c.Owner)
			}
		}},
	{"assigned the card to nobody", func() *hist {
		b := newHist().created()
		b.add(assign(ana, "ana", "github:ana", "card")(b, b.fold()))
		return b
	}, assign(ana, "ana", "", "card"),
		func(t *testing.T, _ *hist, before, c state.Card) {
			if before.Owner != "github:ana" || c.Owner != "" || c.EffectiveOwner() != "" {
				t.Errorf("Owner %q → %q", before.Owner, c.Owner)
			}
		}},
	{"assigned the step for this visit", func() *hist { return ownedBy("github:ana") }, assign(ana, "ana", "github:bob", "step"),
		func(t *testing.T, _ *hist, _, c state.Card) {
			if c.StepAssignee != "github:bob" || c.EffectiveOwner() != "github:bob" {
				t.Errorf("StepAssignee %q", c.StepAssignee)
			}
		}},
	{"assigned the step for another visit", func() *hist { return newHist().created() },
		func(b *hist, c state.Card) ev {
			c.Epoch = otherID
			return assign(ana, "ana", "github:bob", "step")(b, c)
		}, nil},
	{"assigned by someone who does not own the card", func() *hist { return ownedBy("github:ana") },
		assign(bob, "bob", "github:bob", "card"), nil},
	{"assigned on a done card", func() *hist { return newHist().created().then(done) }, assign(ana, "ana", "github:bob", "card"), nil},
	{"assigned with an unknown scope", func() *hist { return newHist().created() }, assign(ana, "ana", "github:bob", "board"), nil},
}

// TestApprovalsLiveUntilTheirStepIsLeftUnpassedOrEntered: an approval reaches later
// steps through step_entered; a reject drops the approvals of its from and to steps,
// and only those.
func TestApprovalsLiveUntilTheirStepIsLeftUnpassedOrEntered(t *testing.T) {
	steps := func(c state.Card) []string {
		var out []string
		for _, a := range c.Approvals {
			out = append(out, a.Step)
		}
		return out
	}
	b := newHist().created().atGate()
	approveHere := func() { b.add(approve(ana, "ana")(b, b.fold())) }
	enter := func(step string) {
		b.add(ev{kind: event.StepEntered, step: step, data: event.StepEnteredData{From: b.fold().Step}})
	}
	approveHere()
	for _, step := range []string{"review", "deploy"} {
		enter(step)
		b.atGate()
		approveHere()
	}
	if got := steps(b.fold()); !slices.Equal(got, []string{"plan", "review", "deploy"}) {
		t.Fatalf("approvals after three gates = %v; step_entered must keep the approvals of the steps passed", got)
	}
	b.add(check("exit", "needs_human", 0, strp(b.run)))
	b.add(ev{kind: event.Rejected, actor: ana, author: "ana", text: reason,
		data: event.RejectedData{Epoch: b.fold().Epoch, From: "deploy", To: "review"}})
	c := b.fold()
	if c.Step != "review" || !slices.Equal(steps(c), []string{"plan"}) || len(c.Warnings) != 0 {
		t.Errorf("after rejecting deploy to review: step %s, approvals %v, warnings %q; want only plan's left",
			c.Step, steps(c), c.Warnings)
	}
}

// TestOwnerOrder: the card owner, else this visit's assignee, else the step's owner,
// else anyone. A step assignment never outranks the card owner and ends with its visit.
func TestOwnerOrder(t *testing.T) {
	b := ownedBy("github:carol")
	owner := func(want string) {
		t.Helper()
		c := b.fold()
		if got := c.EffectiveOwner(); got != want || len(c.Warnings) != 0 {
			t.Fatalf("EffectiveOwner = %q, want %q (warnings %q)", got, want, c.Warnings)
		}
	}
	assignAs := func(by event.Actor, to, scope string) {
		b.add(assign(by, by.ID[len("github:"):], to, scope)(b, b.fold()))
	}
	enter := func(stepOwner string) {
		b.add(ev{kind: event.StepEntered, step: "fix", data: event.StepEnteredData{From: "plan", StepOwner: stepOwner}})
	}
	owner("github:carol")
	assignAs(carol, "github:bob", "step")
	owner("github:bob")
	enter("github:dave")
	owner("github:dave")
	dave := event.Actor{Kind: event.ActorHuman, ID: "github:dave", Machine: "pc"}
	assignAs(dave, "github:ana", "card")
	owner("github:ana")
	assignAs(ana, "github:bob", "step")
	owner("github:ana")
	assignAs(ana, "", "card")
	owner("github:bob")
	enter("")
	owner("")
	if !b.fold().MayDecide("") {
		t.Error("with no owner anyone, even an unknown author, may decide")
	}
}

func TestConsentFor(t *testing.T) {
	for _, tc := range []struct {
		scope            string
		newVisit         bool
		valid, elsewhere bool
		checkout         string
	}{
		{"card", false, true, false, "aa"},
		{"card", false, false, true, "bb"},
		{"card", true, true, false, "aa"},
		{"step", false, true, false, "aa"},
		{"step", false, false, true, "bb"},
		{"step", true, false, false, "aa"},
		{"step", true, false, false, "bb"},
	} {
		b := newHist().created()
		b.add(take(ana, "ana", tc.scope)(b, b.fold()))
		if tc.newVisit {
			b.add(ev{kind: event.StepEntered, step: "fix", data: event.StepEnteredData{From: "plan"}})
		}
		if valid, elsewhere := b.fold().ConsentFor(tc.checkout); valid != tc.valid || elsewhere != tc.elsewhere {
			t.Errorf("scope %s, new visit %v, in %s: ConsentFor = %v, %v; want %v, %v", tc.scope, tc.newVisit, tc.checkout,
				valid, elsewhere, tc.valid, tc.elsewhere)
		}
	}
	if valid, elsewhere := newHist().created().fold().ConsentFor("aa"); valid || elsewhere {
		t.Error("a card never taken has no consent anywhere")
	}
}

func TestSameLogin(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"github:ana", "ana", true}, {"ana", "github:ana", true}, {"github:ana", "github:ana", true},
		{"github:Ana", "ana", true}, {"github:ana", "github:ANA", true},
		{"github:ana", "bob", false}, {"github:ana", "", false}, {"", "", false}, {"github:", "", false},
	} {
		if got := state.SameLogin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameLogin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// TestStampsNameTheRecordsTheInboxShows: Since is the record that last moved the card;
// an ignored record and one that leaves the place alone do not change it. OwnerSet
// and AssigneeSet are the assignments, and a new visit drops the step's.
func TestStampsNameTheRecordsTheInboxShows(t *testing.T) {
	b := ownedBy("").atGate()
	park := b.h.Records[len(b.h.Records)-1]
	b.add(approve(ana, "ana")(b, b.fold())) // passes the gate: moves the card
	b.add(ev{kind: event.Parked, data: event.ParkedData{Status: "awaiting_human", Reason: "gate"}})
	again := b.h.Records[len(b.h.Records)-1]
	if c := b.fold(); c.Since.Event != again.ID || c.Since.At != again.TS || park.ID == again.ID {
		t.Fatalf("Since %+v, want the second park %s", c.Since, again.ID)
	}
	b.add(assign(ana, "ana", "github:bob", "card")(b, b.fold()))
	owner := b.h.Records[len(b.h.Records)-1]
	b.add(assign(bob, "bob", "github:bob", "step")(b, b.fold()))
	step := b.h.Records[len(b.h.Records)-1]
	b.add(approve(carol, "carol")(b, b.fold())) // carol is not the owner: ignored
	c := b.fold()
	if c.Since.Event != again.ID || c.OwnerSet != (state.Stamp{owner.ID, "ana", owner.TS}) || c.AssigneeSet != (state.Stamp{step.ID, "bob", step.TS}) {
		t.Fatalf("Since %+v, OwnerSet %+v, AssigneeSet %+v", c.Since, c.OwnerSet, c.AssigneeSet)
	}
	mv := moved("build")
	mv.actor, mv.author = bob, "bob" // bob owns the card now
	b.add(mv)
	if c := b.fold(); c.AssigneeSet != (state.Stamp{}) || c.OwnerSet.Event != owner.ID || c.Since.Event != b.head {
		t.Fatalf("after a move: Since %+v, OwnerSet %+v, AssigneeSet %+v", c.Since, c.OwnerSet, c.AssigneeSet)
	}
}

// sentBack is a rejected event of the card's current visit, sent back into step to.
func sentBack(by event.Actor, author, why, to string) func(*hist, state.Card) ev {
	return func(_ *hist, c state.Card) ev {
		return ev{kind: event.Rejected, actor: by, author: author, text: map[string]string{"reason": why},
			data: event.RejectedData{Epoch: c.Epoch, From: c.Step, To: to}}
	}
}

func TestRejectedFromRunning(t *testing.T) {
	b := newHist().running()
	before := b.fold()
	if before.Status != state.Running || before.Launches != 1 {
		t.Fatalf("setup: %s, launches %d", before.Status, before.Launches)
	}
	b.add(sentBack(ana, "ana", "use X", "plan")(b, before))
	c := b.fold()
	is(t, c, state.Idle, state.Enter)
	if c.Active != nil || c.Feedback == nil || c.Feedback.Text != "use X" || c.Feedback.Source != "reject" ||
		c.Attempts != 0 || c.Launches != 0 || c.Resumes != 0 || c.Epoch != b.head || c.Epoch == before.Epoch {
		t.Fatalf("card = %+v, Feedback %+v", c, c.Feedback)
	}
}

func TestRejectedFromIdle(t *testing.T) {
	b := newHist().created()
	b.add(sentBack(ana, "ana", "use X", "plan")(b, b.fold()))
	c := b.fold()
	is(t, c, state.Idle, state.Enter)
	if c.Feedback == nil || c.Feedback.Text != "use X" {
		t.Fatalf("Feedback %+v", c.Feedback)
	}
}

func TestRejectedFromInterrupted(t *testing.T) {
	b := newHist().running().interrupt()
	before := b.fold()
	if before.Status != state.Interrupted {
		t.Fatalf("setup: %s", before.Status)
	}
	b.add(sentBack(ana, "ana", "use X", "plan")(b, before))
	c := b.fold()
	is(t, c, state.Idle, state.Enter)
	if c.Feedback == nil || c.Feedback.Text != "use X" || c.Attempts != 0 || c.Resumes != 0 {
		t.Fatalf("Feedback %+v, attempts %d, resumes %d", c.Feedback, c.Attempts, c.Resumes)
	}
}

func TestRejectedRefusedWhenStopped(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   func(*hist, state.Card) ev
	}{
		{"a reason", sentBack(ana, "ana", "use X", "plan")},
		{"no reason", sentBack(ana, "ana", "", "plan")},
		{"a stale epoch", func(b *hist, c state.Card) ev { c.Epoch = otherID; return sentBack(ana, "ana", "use X", "plan")(b, c) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := stopRun(newHist().running())
			before := b.fold()
			if before.Status != state.Stopped {
				t.Fatalf("setup: %s", before.Status)
			}
			b.add(tc.ev(b, before))
			if after := b.fold(); !ignored(before, after) || after.Status != state.Stopped {
				t.Errorf("want the event ignored while stopped: %s, warnings %q", after.Status, after.Warnings)
			}
		})
	}
	b := stopRun(newHist().running())
	b.add(sentBack(ana, "ana", "use X", "plan")(b, b.fold()))
	if w := b.fold().Warnings; len(w) == 0 || !strings.Contains(w[len(w)-1], "stopped") {
		t.Errorf("warnings %q do not name stopped", w)
	}
}

func TestRejectedByAStrangerIgnored(t *testing.T) {
	b := ownedBy("github:ana").running()
	before := b.fold()
	b.add(sentBack(bob, "github:bob", "use X", "plan")(b, before))
	if after := b.fold(); !ignored(before, after) || after.Status != state.Running {
		t.Fatalf("want bob's event ignored while ana's card runs: %s, warnings %q", after.Status, after.Warnings)
	}
}

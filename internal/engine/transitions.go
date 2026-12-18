package engine

import (
	"slices"

	"berimbau/internal/board"
	"berimbau/internal/flow"
)

// Pseudo-nodes of the flow map: the ends of an edge that are not steps. No step id
// starts with @.
const (
	NodeNew    = "@new"    // where `add` comes from
	NodeHuman  = "@human"  // the card waits for a person
	NodeDone   = "@done"   // the card is done
	NodeFailed = "@failed" // attempts used up with on_exhausted = "failed"
)

// What moves a card along an Edge.
const (
	OnNew         = "new"          // `add` creates the card in the first step
	OnExitPass    = "exit_pass"    // the step passed: to the next step, or to its gate
	OnExitFail    = "exit_fail"    // an exit check failed, or a check or the agent asked for a person
	OnEnterFail   = "enter_fail"   // an enter or when check did not let the step start
	OnExhausted   = "exhausted"    // attempts or resumes used up, or not_yet repeated
	OnGateApprove = "gate_approve" // `ok`
	OnGateReject  = "gate_reject"  // `back` at the step's gate (stored kind: rejected)
	OnReject      = "reject"       // `back --to <step>`, or `back` of a running, idle or interrupted card
	OnTimeout     = "timeout"      // the run failed, timed out or was interrupted
	OnStopped     = "stopped"      // `stop`
	OnDone        = "done"         // the last step passed
	OnTooHeavy    = "too_heavy"    // the step weighs more than the machine's wip
	OnLanded      = "landed"       // an enter or exit check said the work is already delivered
)

// Edge is one way a card moves, from a step or a pseudo-node to another.
type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
	On   string `json:"on"`
	Note string `json:"note,omitempty"`
}

// FlowStep is a step of the board as the flow map shows it.
type FlowStep struct {
	ID          string   `json:"id"`
	Role        string   `json:"role"`
	Agents      []string `json:"agents"` // names, board order
	Enter       []string `json:"enter"`  // check names
	Exit        []string `json:"exit"`
	Gate        string   `json:"gate"`
	MaxAttempts int      `json:"max_attempts"` // resolved: step > defaults > engine
	OnExhausted string   `json:"on_exhausted"` // resolved
}

// FlowMap is the board as data: what `flow --json` prints.
type FlowMap struct {
	Flow        string     `json:"flow"`                   // flow.Short of HEAD:.berimbau, "" when there is none
	FlowProblem string     `json:"flow_problem,omitempty"` // flow.Local.Problem: not_git | uncommitted | dirty
	Steps       []FlowStep `json:"steps"`
	Edges       []Edge     `json:"edges"`
}

// Map is the loaded board b, with the flow version local says this checkout has.
func Map(b *board.Board, local flow.Local) FlowMap {
	m := FlowMap{Flow: flow.Short(local.Tree), FlowProblem: local.Problem, Steps: []FlowStep{}, Edges: Transitions(b)}
	for _, s := range b.Steps {
		lim := b.Limits(s.ID)
		fs := FlowStep{ID: s.ID, Role: s.Role, Agents: []string{}, Enter: checkNames(s.Enter), Exit: checkNames(s.Exit),
			Gate: "none", MaxAttempts: lim.MaxAttempts, OnExhausted: lim.OnExhausted}
		if s.Gate == "human" {
			fs.Gate = s.Gate
		}
		for _, a := range s.Agents {
			fs.Agents = append(fs.Agents, a.Name)
		}
		m.Steps = append(m.Steps, fs)
	}
	return m
}

func checkNames(refs []board.CheckRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.Check)
	}
	return out
}

// edges collects edges once per (from, to, on), in the order first added. A second
// reason for the same edge joins its note.
type edges []Edge

func (es *edges) add(from, to, on, note string) {
	i := slices.IndexFunc(*es, func(e Edge) bool { return e.From == from && e.To == to && e.On == on })
	switch {
	case i < 0:
		*es = append(*es, Edge{From: from, To: to, On: on, Note: note})
	case note != "":
		(*es)[i].Note += "; " + note
	}
}

// Transitions is every way a card moves on b, as Decide, `ok`, `back` and
// `stop` do it. It is pure. `move` and `cancel` are a person overriding
// the flow, and board_changed, workspace_failed and run_file_refused are the checkout failing: none of
// them is an edge. A change to a Decide rule changes this in the same commit; the
// Decide table tests check it.
func Transitions(b *board.Board) []Edge {
	var out, human edges
	if len(b.Steps) > 0 {
		out.add(NodeNew, b.Steps[0].ID, OnNew, "")
	}
	var agentSteps []string
	canFail := false
	for _, s := range b.Steps {
		lim := b.Limits(s.ID)
		agents, checks, gated := len(s.Agents) > 0, len(s.Exit) > 0, s.Gate == "human"
		next := s.Next
		if next == "" {
			next = NodeDone
		}
		exhausted := NodeHuman
		if lim.OnExhausted == "failed" {
			exhausted, canFail = NodeFailed, true
		}
		if agents {
			agentSteps = append(agentSteps, s.ID)
		}

		switch {
		case gated:
			out.add(s.ID, NodeHuman, OnExitPass, "waits at the gate")
			human.add(NodeHuman, next, OnGateApprove, "passes the gate of "+s.ID)
		case s.Next == "":
			out.add(s.ID, NodeDone, OnDone, "")
		default:
			out.add(s.ID, s.Next, OnExitPass, "")
		}
		if agents {
			human.add(NodeHuman, s.ID, OnGateApprove, "answers the agent of "+s.ID+": its exit checks run")
		}
		if agents && gated {
			human.add(NodeHuman, s.ID, OnGateReject, "")
		}
		if checks || len(s.Enter) > 0 {
			out.add(s.ID, NodeDone, OnLanded, "a check says the work is already delivered (exit 77)")
		}

		if len(s.Enter) > 0 || slices.ContainsFunc(s.Agents, func(a board.AgentEntry) bool { return len(a.When) > 0 }) {
			out.add(s.ID, NodeHuman, OnEnterFail, "a check failed or needs a person, or no agent matched")
		}
		if agents && checks {
			out.add(s.ID, s.ID, OnExitFail, "new attempt with the feedback")
		}
		if agents || checks {
			out.add(s.ID, NodeHuman, OnExitFail, "a check or the agent asks for a person")
		}
		if agents {
			out.add(s.ID, s.ID, OnTimeout, "runs again")
		}
		switch {
		case agents:
			out.add(s.ID, exhausted, OnExhausted, "attempts used up")
			// Both ask a person whatever on_exhausted says.
			out.add(s.ID, NodeHuman, OnExhausted, "resumes used up, or not_yet repeated with no new commit")
		case checks:
			out.add(s.ID, exhausted, OnExhausted, "a failing check parks at once")
		}
		// wip is at least 1 and not part of the board: any heavier step may not fit.
		if lim.Units() > 1 {
			out.add(s.ID, NodeHuman, OnTooHeavy, "on a machine whose wip is below the step's weight")
		}
		out.add(s.ID, NodeHuman, OnStopped, "`take` brings it back")
	}

	for _, id := range agentSteps {
		human.add(NodeHuman, id, OnReject, "")
	}
	// `back` from a card running, idle or interrupted in any step, to itself or another.
	for _, s := range b.Steps {
		for _, id := range agentSteps {
			out.add(s.ID, id, OnReject, "sent back while running, idle or interrupted")
		}
	}
	out = append(out, human...)
	if canFail {
		for _, id := range agentSteps {
			out.add(NodeFailed, id, OnReject, "")
		}
	}
	for _, id := range agentSteps {
		out.add(NodeDone, id, OnReject, "reopens the card")
	}
	if out == nil {
		return []Edge{}
	}
	return out
}

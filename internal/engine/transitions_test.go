package engine_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
	"berimbau/internal/state"
)

// checkEdge fails when a, what Decide returned for x, moves the card along an edge
// that Transitions does not declare for x's step and limits.
func checkEdge(t *testing.T, x in, a engine.Action) {
	t.Helper()
	st, s := x.step, x.step.ID
	exhausted := engine.NodeHuman
	if x.lim.OnExhausted == "failed" {
		exhausted = engine.NodeFailed
	}
	approved := st.Gate == "human" && x.card.GateApproved
	into := false // any edge into s will do
	var need []engine.Edge
	want := func(from, to, on string) { need = append(need, engine.Edge{From: from, To: to, On: on}) }

	switch a := a.(type) {
	case engine.Advance:
		if approved {
			want(engine.NodeHuman, a.To, engine.OnGateApprove)
		} else {
			want(s, a.To, engine.OnExitPass)
		}
	case engine.Done:
		if approved {
			want(engine.NodeHuman, engine.NodeDone, engine.OnGateApprove)
		} else {
			want(s, engine.NodeDone, engine.OnDone)
		}
	case engine.Land:
		want(s, engine.NodeDone, engine.OnLanded)
	case engine.Park:
		to := engine.NodeHuman
		if a.Status == state.Failed {
			to = engine.NodeFailed
		}
		switch a.Reason {
		case engine.ReasonGate:
			want(s, to, engine.OnExitPass)
		case engine.ReasonAttemptsExhausted, engine.ReasonResumesExhausted, engine.ReasonNotYetRepeated:
			want(s, to, engine.OnExhausted)
		case engine.ReasonNoAgentMatched:
			want(s, to, engine.OnEnterFail)
		case engine.ReasonTooHeavy:
			want(s, to, engine.OnTooHeavy)
		case engine.ReasonBoardChanged, engine.ReasonWorkspaceFailed:
			// no edge: the board or the checkout failed, not the flow
		default:
			t.Fatalf("no edge rule for park reason %q", a.Reason)
		}
	case engine.Launch:
		switch {
		case a.ResumeOf != nil:
			want(s, s, engine.OnTimeout)
		case x.card.Attempts > 0 && x.card.Feedback != nil:
			want(s, s, engine.OnExitFail)
		case x.card.Attempts > 0:
			want(s, s, engine.OnTimeout)
		default:
			into = true
		}
	case engine.RecordCheck:
		outcome := a.Result.Outcome
		switch {
		case (a.Job.Phase == engine.EnterCheck || a.Job.Phase == engine.WhenCheck) && outcome != "pass":
			want(s, engine.NodeHuman, engine.OnEnterFail)
		case a.Job.Phase == engine.ExitCheck && outcome == "pass":
			// no edge: the card stays in its exit checks
		case a.Job.Phase == engine.ExitCheck && outcome == "fail" && len(st.Agents) == 0:
			want(s, exhausted, engine.OnExhausted)
		case a.Job.Phase == engine.ExitCheck && outcome == "fail":
			want(s, s, engine.OnExitFail)
		case a.Job.Phase == engine.ExitCheck && outcome == "needs_human":
			want(s, engine.NodeHuman, engine.OnExitFail)
		default:
			t.Fatalf("no edge rule for a %s check that ended %q", a.Job.Phase, outcome)
		}
	case engine.Finish:
		switch a.Outcome {
		case "failed", "timeout":
			want(s, s, engine.OnTimeout)
		case "needs_human":
			want(s, engine.NodeHuman, engine.OnExitFail)
		case "done", "not_yet", "stopped":
			// no edge: the card does not move
		default:
			t.Fatalf("no edge rule for a run that ended %q", a.Outcome)
		}
	case engine.Nothing, engine.NoRoom, engine.Yield, engine.Hold, engine.DropJob, engine.CloseOrphan, engine.Adopt, engine.LoseLaunch,
		engine.Interrupt, engine.Backstop, engine.RunCheck, engine.WaitCheck, engine.PrepareWorkspace, engine.ReleaseWorkspace:
		// no edge: bookkeeping inside a step
	default:
		t.Fatalf("no edge rule for action %T", a)
	}
	if !into && need == nil {
		return
	}

	st.MaxAttempts, st.OnExhausted = &x.lim.MaxAttempts, &x.lim.OnExhausted
	st.Weight = &x.lim.Weight
	b := &board.Board{Steps: []board.Step{st}}
	if st.Next != "" && st.Next != s {
		b.Steps = append(b.Steps, board.Step{ID: st.Next, Agents: []board.AgentEntry{{Name: "stub"}}})
	}
	declared := engine.Transitions(b)
	if into && !slices.ContainsFunc(declared, func(e engine.Edge) bool { return e.To == s }) {
		t.Errorf("%s: no edge into %q in %v", show(a), s, edgeList(declared))
	}
	for _, n := range need {
		if !slices.Contains(edgeList(declared), edgeString(n)) {
			t.Errorf("%s: Transitions does not declare %s; it has %v", show(a), edgeString(n), edgeList(declared))
		}
	}
}

func edgeString(e engine.Edge) string { return fmt.Sprintf("%s>%s:%s", e.From, e.To, e.On) }

func edgeList(es []engine.Edge) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, edgeString(e))
	}
	return out
}

func agentStep(id, next string, exit ...string) board.Step {
	s := board.Step{ID: id, Next: next, Agents: []board.AgentEntry{{Name: id + "ner"}}, Gate: "none"}
	for _, c := range exit {
		s.Exit = append(s.Exit, board.CheckRef{Check: c})
	}
	return s
}

func checkStep(id, next string, exit ...string) board.Step {
	s := agentStep(id, next, exit...)
	s.Agents = nil
	return s
}

func gatedStep(s board.Step) board.Step { s.Gate = "human"; return s }

func boardOf(steps ...board.Step) *board.Board { return &board.Board{Steps: steps} }

var (
	plainBoard = boardOf(agentStep("plan", "build"), agentStep("build", "validate", "tests"), checkStep("validate", "", "tests"))
	gateBoard  = boardOf(gatedStep(agentStep("plan", "ship")), gatedStep(agentStep("ship", "")))
	gatedCheck = boardOf(agentStep("build", "validate"), gatedStep(checkStep("validate", "", "tests")))
	failBoard  = boardOf(
		func() board.Step {
			s := agentStep("plan", "build")
			s.OnExhausted = ptr("failed")
			return s
		}(), agentStep("build", ""))
	oneStep    = boardOf(agentStep("do", ""))
	cycleBoard = boardOf(agentStep("a", "b", "t"), agentStep("b", "a"), agentStep("c", "c", "t"))
)

func wantEdges(t *testing.T, b *board.Board, want []string) {
	t.Helper()
	got := edgeList(engine.Transitions(b))
	if !slices.Equal(got, want) {
		t.Errorf("edges:\ngot  %s\nwant %s", strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

func wantHas(t *testing.T, b *board.Board, has, lacks []string) {
	t.Helper()
	got := edgeList(engine.Transitions(b))
	for _, e := range has {
		if !slices.Contains(got, e) {
			t.Errorf("missing %s in %v", e, got)
		}
	}
	for _, e := range lacks {
		if slices.Contains(got, e) {
			t.Errorf("unexpected %s", e)
		}
	}
}

func TestTransitionsExactEdges(t *testing.T) {
	wantEdges(t, plainBoard, []string{
		"@new>plan:new",
		"plan>build:exit_pass",
		"plan>@human:exit_fail",
		"plan>plan:timeout",
		"plan>@human:exhausted",
		"plan>@human:stopped",
		"build>validate:exit_pass",
		"build>@done:landed",
		"build>build:exit_fail",
		"build>@human:exit_fail",
		"build>build:timeout",
		"build>@human:exhausted",
		"build>@human:stopped",
		"validate>@done:done",
		"validate>@done:landed",
		"validate>@human:exit_fail",
		"validate>@human:exhausted",
		"validate>@human:stopped",
		"plan>plan:reject",
		"plan>build:reject",
		"build>plan:reject",
		"build>build:reject",
		"validate>plan:reject",
		"validate>build:reject",
		"@human>plan:gate_approve",
		"@human>build:gate_approve",
		"@human>plan:reject",
		"@human>build:reject",
		"@done>plan:reject",
		"@done>build:reject",
	})
	if !reflect.DeepEqual(engine.Transitions(plainBoard), engine.Transitions(plainBoard)) {
		t.Error("two calls differ")
	}
}

func TestTransitionsGate(t *testing.T) {
	wantHas(t, gateBoard, []string{
		"plan>@human:exit_pass", "ship>@human:exit_pass",
		"@human>ship:gate_approve", "@human>@done:gate_approve",
		"@human>plan:gate_reject", "@human>ship:gate_reject",
	}, []string{"plan>ship:exit_pass", "ship>@done:done"})
}

func TestTransitionsGatedChecksOnly(t *testing.T) {
	wantHas(t, gatedCheck, []string{"validate>@human:exit_pass", "@human>@done:gate_approve"},
		[]string{"@human>validate:gate_reject", "@human>validate:reject", "@done>validate:reject", "@human>validate:gate_approve"})
}

func TestTransitionsOnExhaustedFailed(t *testing.T) {
	wantHas(t, failBoard, []string{
		"plan>@failed:exhausted", "plan>@human:exhausted", "build>@human:exhausted",
		"@failed>plan:reject", "@failed>build:reject",
	}, []string{"build>@failed:exhausted"})
	all := boardOf(agentStep("plan", "build"), agentStep("build", ""))
	all.Defaults.OnExhausted = ptr("failed")
	wantHas(t, all, []string{"plan>@failed:exhausted", "build>@failed:exhausted"}, nil)
}

func TestTransitionsEnterFail(t *testing.T) {
	enter := agentStep("s", "")
	enter.Enter = []board.CheckRef{{Check: "pr"}}
	when := agentStep("s", "")
	when.Agents = []board.AgentEntry{{Name: "a"}, {Name: "b", When: []board.CheckRef{{Check: "ui"}}}}
	wantHas(t, boardOf(enter), []string{"s>@human:enter_fail"}, nil)
	wantHas(t, boardOf(when), []string{"s>@human:enter_fail"}, nil)
	wantHas(t, oneStep, nil, []string{"do>@human:enter_fail"})
}

func TestTransitionsOneStepNoChecks(t *testing.T) {
	wantHas(t, oneStep, []string{"do>@done:done"}, []string{"do>do:exit_fail"})
}

func TestTransitionsCycleAndSelfNext(t *testing.T) {
	wantHas(t, cycleBoard, []string{"a>b:exit_pass", "b>a:exit_pass", "c>c:exit_pass", "c>c:exit_fail", "c>c:timeout"}, nil)
	got := edgeList(engine.Transitions(cycleBoard))
	sorted := slices.Sorted(slices.Values(got))
	if len(slices.Compact(sorted)) != len(got) {
		t.Errorf("duplicate edges in %v", got)
	}
}

func TestTransitionsNodesExist(t *testing.T) {
	for _, b := range []*board.Board{plainBoard, gateBoard, gatedCheck, failBoard, oneStep, cycleBoard} {
		nodes := append(b.StepIDs(), engine.NodeNew, engine.NodeHuman, engine.NodeDone, engine.NodeFailed)
		for _, e := range engine.Transitions(b) {
			if !slices.Contains(nodes, e.From) || !slices.Contains(nodes, e.To) {
				t.Errorf("%s: a node is not on the board %v", edgeString(e), b.StepIDs())
			}
		}
	}
}

func TestMapSteps(t *testing.T) {
	own := agentStep("own", "inherit", "lint", "tests")
	own.Role, own.MaxAttempts, own.OnExhausted = "execution", ptr(5), ptr("awaiting_human")
	own.Agents = []board.AgentEntry{{Name: "first"}, {Name: "second"}}
	own.Enter = []board.CheckRef{{Check: "pr"}}
	b := boardOf(own, board.Step{ID: "inherit"})

	m := engine.Map(b, flow.Local{Tree: treeA})
	want := engine.FlowStep{ID: "inherit", Agents: []string{}, Enter: []string{}, Exit: []string{}, Gate: "none",
		MaxAttempts: 3, OnExhausted: "awaiting_human"}
	if !reflect.DeepEqual(m.Steps[1], want) {
		t.Errorf("engine defaults: got %+v", m.Steps[1])
	}
	want = engine.FlowStep{ID: "own", Role: "execution", Agents: []string{"first", "second"}, Enter: []string{"pr"},
		Exit: []string{"lint", "tests"}, Gate: "none", MaxAttempts: 5, OnExhausted: "awaiting_human"}
	if !reflect.DeepEqual(m.Steps[0], want) {
		t.Errorf("step limits: got %+v", m.Steps[0])
	}
	if m.Flow != strings.Repeat("a", 12) || m.FlowProblem != "" {
		t.Errorf("flow %q problem %q", m.Flow, m.FlowProblem)
	}

	b.Defaults = board.Limits{MaxAttempts: ptr(7), OnExhausted: ptr("failed")}
	m = engine.Map(b, flow.Local{Problem: flow.NotGit})
	if got := m.Steps[1]; got.MaxAttempts != 7 || got.OnExhausted != "failed" {
		t.Errorf("[defaults]: got %+v", got)
	}
	if got := m.Steps[0]; got.MaxAttempts != 5 || got.OnExhausted != "awaiting_human" {
		t.Errorf("the step beats [defaults]: got %+v", got)
	}
	for _, p := range []string{flow.NotGit, flow.Uncommitted} {
		if m := engine.Map(b, flow.Local{Problem: p}); m.Flow != "" || m.FlowProblem != p {
			t.Errorf("%s: flow %q problem %q", p, m.Flow, m.FlowProblem)
		}
	}

	data, err := json.Marshal(engine.Map(&board.Board{}, flow.Local{}))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); got != `{"flow":"","steps":[],"edges":[]}` {
		t.Errorf("empty board: %s", got)
	}
	data, _ = json.Marshal(m.Steps[1])
	if strings.Contains(string(data), "null") {
		t.Errorf("null list: %s", data)
	}
}

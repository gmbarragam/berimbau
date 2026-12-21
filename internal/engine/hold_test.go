package engine_test

import (
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// Each puts x on one of HoldFor's holds, and only that one.
func untaken(x *in) { x.card.Consent = nil }

func takenElsewhere(x *in) {
	x.card.Consent = &state.Consent{Event: takeID, By: "github:bob", Machine: "desktop", Checkout: other, Scope: "card"}
}

func stepConsentOfAnEarlierVisit(x *in) {
	x.card.Consent = &state.Consent{Event: takeID, By: "github:ana", Machine: "laptop", Checkout: me, Scope: "step", Epoch: runB}
}

func engineTooOld(x *in) {
	v := *active
	v.MinEngine = "9.0.0"
	x.env.Flow.Active = &v
}

func noActiveFlow(x *in) { x.env.Flow.Active = nil }
func notGit(x *in)       { x.env.Flow.Local = flow.Local{Problem: flow.NotGit} }
func uncommitted(x *in) {
	x.env.Flow.Local = flow.Local{Commit: active.Commit, Problem: flow.Uncommitted}
}
func dirty(x *in)           { x.env.Flow.Local.Problem = flow.Dirty }
func outdated(x *in)        { x.env.Flow.Local.Tree = treeB }
func pinnedElsewhere(x *in) { x.card.FlowPin = treeB }

func hold(reason, detail string) engine.Hold { return engine.Hold{Reason: reason, Detail: detail} }

var (
	needsTake    = hold(engine.HoldNeedsTake, "run `berimbau take "+cardID+"`")
	needsUpdate  = hold(engine.HoldNeedsTake, "no active flow version: run `berimbau update --yes`")
	tooOld       = hold(engine.HoldEngineTooOld, "board needs engine ≥ 9.0.0: install a newer berimbau: `berimbau upgrade`")
	noActive     = hold(engine.HoldNoActiveFlow, "no active flow version: run `berimbau update`")
	unversioned  = hold(engine.HoldFlowUnversioned, "`.berimbau/` is not committed")
	flowDirty    = hold(engine.HoldFlowDirty, "`.berimbau/` has uncommitted changes")
	flowOutdated = hold(engine.HoldFlowOutdated, "flow outdated: this checkout's `.berimbau/` is bbbbbbbbbbbb, the board runs aaaaaaaaaaaa: "+
		"run `berimbau update` if this branch's upstream has aaaaaaaaaaaa or a newer flow, or switch to (or merge in) a branch that has aaaaaaaaaaaa")
	flowChanged = hold(engine.HoldFlowChanged, "card is on flow bbbbbbbbbbbb, the board is on aaaaaaaaaaaa: `berimbau take "+cardID+"` continues on the new flow")
)

// TestRowHHolds is one row per hold, in HoldFor's order, each with the next hold
// down also present to show the first match wins.
func TestRowHHolds(t *testing.T) {
	idle := at(idleCard())
	decide(t, []row{
		{"taken elsewhere, flow outdated: nothing", idle.with(takenElsewhere).with(outdated), engine.Nothing{}},
		{"untaken, flow outdated: needs_take, not flow_outdated", idle.with(untaken).with(outdated), needsTake},
		{"step consent of an earlier visit", idle.with(stepConsentOfAnEarlierVisit).with(dirty),
			hold(engine.HoldNeedsTake, "run `berimbau take "+cardID+"` for step fix")},
		{"untaken, no active flow: take would be refused", idle.with(untaken).with(noActiveFlow), needsUpdate},
		{"step consent of an earlier visit, no active flow: no step suffix",
			idle.with(stepConsentOfAnEarlierVisit).with(noActiveFlow), needsUpdate},
		{"engine too old, no other problem", idle.with(engineTooOld).with(dirty), tooOld},
		{"no active flow, checkout dirty", idle.with(noActiveFlow).with(dirty), noActive},
		{"not a git checkout", idle.with(notGit), unversioned},
		{"uncommitted, pinned elsewhere", idle.with(uncommitted).with(pinnedElsewhere), unversioned},
		{"dirty and outdated", idle.with(dirty).with(outdated), flowDirty},
		{"outdated, pinned elsewhere", idle.with(outdated).with(pinnedElsewhere), flowOutdated},
		{"the card is pinned to another flow", idle.with(pinnedElsewhere), flowChanged},
		{"near miss: no hold falls to row 15", idle,
			engine.RunCheck{Job: enterJob(1, 0), Check: routed.Enter[0], Timeout: limits.CheckTimeout}},
	})
}

// TestEngineTooOldNamesTheUpgradeCommand: the hold names the command its facts carry,
// `berimbau upgrade` (tooOld above) when they carry none.
func TestEngineTooOldNamesTheUpgradeCommand(t *testing.T) {
	brew := func(x *in) { x.env.Flow.UpgradeCommand = "brew upgrade berimbau" }
	decide(t, []row{
		{"homebrew", at(idleCard()).with(engineTooOld).with(brew),
			hold(engine.HoldEngineTooOld, "board needs engine ≥ 9.0.0: install a newer berimbau: `brew upgrade berimbau`")},
	})
}

// TestFlowChangedSaysWhatTheNewFlowCannotCarry: the detail names the lost step or
// agent; a nil board, or one that has both, leaves it as it was.
func TestFlowChangedSaysWhatTheNewFlowCannotCarry(t *testing.T) {
	onBoard := func(steps ...board.Step) func(*in) {
		return func(x *in) { x.env.Flow.Board = &board.Board{Steps: steps} }
	}
	withAgent := func(name string) board.Step { // at entry 1, where run's agent ran
		return board.Step{ID: "fix", Agents: []board.AgentEntry{{Name: "first"}, {Name: name}}}
	}
	a := run(runA, me)
	move := "`berimbau move " + cardID + " <step>`, then `berimbau take " + cardID + "`"
	changed := func(why string) engine.Hold {
		return hold(engine.HoldFlowChanged, "card is on flow bbbbbbbbbbbb, the board is on aaaaaaaaaaaa: "+why)
	}
	gone := changed("step fix has no agent " + a.Agent + " at entry 1 to resume run " + runA +
		": restore the agent and run `berimbau update`, or " + move)
	idle := at(idleCard()).with(pinnedElsewhere)
	interrupted := at(interruptedCard(a, 0)).with(pinnedElsewhere)
	decide(t, []row{
		{"nil board", idle, flowChanged},
		{"the board has the step", idle.with(onBoard(withAgent("other"))), flowChanged},
		{"the board lost the step", idle.with(onBoard()), changed("step fix is not on flow aaaaaaaaaaaa: " + move)},
		{"the run's agent is gone", interrupted.with(onBoard(withAgent("other"))), gone},
		{"the run's entry is gone", interrupted.with(onBoard(board.Step{ID: "fix"})), gone},
		{"the run's agent is there", interrupted.with(onBoard(withAgent(a.Agent))), flowChanged},
	})
}

// TestNewerCardKeepsItsRunsAndJobs: an event the engine does not know may have changed
// anything, so no row drops a job, closes a run or releases a workspace.
func TestNewerCardKeepsItsRunsAndJobs(t *testing.T) {
	newer := func(x *in) { x.card.NewerEvent = takeID }
	held := hold(engine.HoldNewerEngine, "written by a newer berimbau: upgrade")
	a := started(run(runA, me))
	done := idleCard()
	done.Status, done.Phase = state.Done, state.Closed
	ws := func(x *in) { x.env.Workspaces, x.facts.Workspace = true, "/ws" }
	decide(t, []row{
		{"a stale job", at(idleCard()).job(exitJob(runB, 0), alive()).with(newer), held},
		{"an orphan run", at(withOrphan(idleCard(), a)).run(runA, exited(exitWith(0))).with(newer), held},
		{"an ended run", at(agentCard(a)).run(runA, exited(exitWith(0))).with(newer), held},
		{"a dead run", at(agentCard(a)).run(runA, dead()).with(newer), held},
		{"a done card with a workspace", at(done).with(ws).with(newer), held},
		{"over every other hold", at(idleCard()).with(takenElsewhere).with(outdated).with(newer), held},
		{"near miss: without it the workspace is released", at(done).with(ws),
			engine.ReleaseWorkspace{Dir: "/ws", Timeout: limits.CheckTimeout}},
	})
}

// TestRowHGuardsEveryBoardRead: the exit checks, a resume and a launch are held, and
// so is the board_changed park; another checkout's judged run stays ahead of row H.
func TestRowHGuardsEveryBoardRead(t *testing.T) {
	a := run(runA, me)
	gone := board.Step{}
	decide(t, []row{
		{"exit checks", at(exitCard(a)).with(untaken), needsTake},
		{"exit checks done: no advance", at(exitCard(a, 0, 1)).with(outdated), flowOutdated},
		{"a resume", at(interruptedCard(a, 0)).with(dirty), flowDirty},
		{"resumes exhausted parks only once the flow is current", at(interruptedCard(a, 2)).with(pinnedElsewhere), flowChanged},
		{"a step the board lost", at(idleCard()).inStep(gone).with(noActiveFlow), noActive},
		{"another checkout's judged run: nothing, before row H", at(exitCard(run(runA, other))).with(untaken), engine.Nothing{}},
		{"near miss: row H passes, row 10 advances", at(exitCard(a, 0, 1)), engine.Advance{To: "validate"}},
	})
}

// TestRowsZeroToEightActUnderEveryHold: what this checkout already started is
// finished whatever holds the card.
func TestRowsZeroToEightActUnderEveryHold(t *testing.T) {
	a := started(run(runA, me))
	stopped := contract.Exit{Code: 143, Signal: "term", Stopped: true, EndedAt: stamp.Of(now.Add(-time.Second))}
	cases := []row{
		{"row 0 drops a stale job", at(idleCard()).job(exitJob(runB, 0), alive()), engine.DropJob{Job: exitJob(runB, 0), Proc: proc0}},
		{"row 1 closes an orphan", at(withOrphan(idleCard(), a)).run(runA, exited(stopped)),
			engine.CloseOrphan{Run: a, Outcome: "superseded", Proc: proc0, Exit: &stopped}},
		{"row 3 adopts", at(claimedCard(run(runA, me))).run(runA, alive()), engine.Adopt{Run: run(runA, me), Proc: proc0}},
		{"row 4 loses a launch", at(claimedCard(run(runA, me))), engine.LoseLaunch{Run: run(runA, me)}},
		{"row 5 finishes a run", at(agentCard(a)).run(runA, exited(exitWith(0))), engine.Finish{Run: a, Outcome: "done", Exit: exitWith(0)}},
		{"row 6 interrupts", at(agentCard(a)).run(runA, dead()), engine.Interrupt{Run: a, Proc: proc0}},
		{"row 7 backstops", at(agentCard(a)).run(runA, aliveWithDeadline(monoNow.Add(-time.Hour))),
			engine.Backstop{Run: a, Proc: procWithDeadline(monoNow.Add(-time.Hour))}},
	}
	for name, h := range map[string]func(*in){
		"taken_elsewhere": takenElsewhere, "needs_take": untaken, "engine_too_old": engineTooOld, "no_active_flow": noActiveFlow,
		"flow_unversioned": notGit, "flow_dirty": dirty, "flow_outdated": outdated, "flow_changed": pinnedElsewhere,
	} {
		t.Run(name, func(t *testing.T) {
			var rows []row
			for _, c := range cases {
				rows = append(rows, row{c.name, c.in.with(h), c.want})
			}
			decide(t, rows)
		})
	}
}

package engine

import (
	"cmp"
	"context"
	"fmt"

	"berimbau/internal/board"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/state"
)

// FlowFacts are this checkout's flow next to the board's active one, read once per
// tick or command.
type FlowFacts struct {
	Active *state.FlowVersion // the board fold's; nil: never set
	Local  flow.Local
	Engine string // Version
	// Board is this checkout's board. nil: it is not loaded (Deps.BoardErr), so hold rows
	// about the board's contents are skipped. This is the only nil board in the engine:
	// it never reaches repoGone, Repo, Step or Limits.
	Board *board.Board
	// UpgradeCommand is Deps.UpgradeCommand.
	UpgradeCommand string
}

// Hold is a fact about this checkout that keeps a card from reading the board. It ends the card's turn like Nothing and writes no event; it clears itself
// once take, update or upgrade fixes its cause.
//
// It is not a park, flow_changed included: both of that hold's sides are already in
// the log, and a park would need an event to leave awaiting_human and a way back to
// the phase it interrupted (half the exit checks done, say). A hold leaves the phase
// where it is, and one take re-pins the card, as a confirmed update does by itself for
// the cards it may move (repin).
type Hold struct{ Reason, Detail string }

// Why a card is held, in the order HoldFor checks them.
const (
	HoldNewerEngine     = "newer_engine"
	HoldTakenElsewhere  = "taken_elsewhere"
	HoldNeedsTake       = "needs_take"
	HoldEngineTooOld    = "engine_too_old"
	HoldNoActiveFlow    = "no_active_flow"
	HoldFlowUnversioned = "flow_unversioned"
	HoldFlowDirty       = "flow_dirty"
	HoldFlowOutdated    = "flow_outdated"
	HoldFlowChanged     = "flow_changed"
	HoldUsageWait       = "usage_wait"
	// HoldCannotRun is view-only, never HoldFor's: auto_take here leaves the free card
	// because no agent of its step can run on this machine.
	HoldCannotRun = "cannot_run"
)

// AboutCheckout reports whether the hold is the same for every card here: engine_too_old
// to flow_outdated.
func (h Hold) AboutCheckout() bool {
	switch h.Reason {
	case HoldEngineTooOld, HoldNoActiveFlow, HoldFlowUnversioned, HoldFlowDirty, HoldFlowOutdated:
		return true
	}
	return false
}

// HoldFor is the first hold, in the order of the Hold constants, that c has in this
// checkout, or nil. It is pure; a closed card has none but newer_engine, since what the
// fold calls closed may not be.
func HoldFor(c state.Card, env Env) *Hold {
	if c.NewerEvent != "" {
		return &Hold{HoldNewerEngine, state.NewerMessage}
	}
	if c.Phase == state.Closed {
		return nil
	}
	switch valid, elsewhere := c.ConsentFor(env.Checkout); {
	case !valid && elsewhere:
		return &Hold{HoldTakenElsewhere, fmt.Sprintf("taken by %s on %s", c.Consent.By, c.Consent.Machine)}
	case !valid && env.Flow.Active == nil: // take is refused until there is a flow
		return &Hold{HoldNeedsTake, "no active flow version: run `berimbau update --yes`"}
	case !valid:
		detail := fmt.Sprintf("run `berimbau take %s`", c.ID)
		if c.Consent != nil && c.Consent.Scope == "step" {
			detail += " for step " + c.Step
		}
		return &Hold{HoldNeedsTake, detail}
	}
	if h := checkoutHold(env.Flow); h != nil {
		return h
	}
	if active := env.Flow.Active.Tree; c.FlowPin != active {
		next := uncarried(c, env.Flow.Board, active)
		if next == "" {
			next = fmt.Sprintf("`berimbau take %s` continues on the new flow", c.ID)
		}
		return &Hold{HoldFlowChanged, fmt.Sprintf("card is on flow %s, the board is on %s: %s",
			flow.Short(c.FlowPin), flow.Short(active), next)}
	}
	// Only an idle card runs again by itself: a stopped one keeps its Limits.
	if c.Status == state.Idle && c.Limits > 0 && waitsFor(env.NotBefore, env.Now) {
		return usageHold(c.ID, env.NotBefore)
	}
	return nil
}

// uncarried is why flow tree, whose board is b, cannot carry c on as it is, with what
// to do about it; "" when it can, or when b is nil. It is pure.
func uncarried(c state.Card, b *board.Board, tree string) string {
	if b == nil {
		return ""
	}
	move := fmt.Sprintf("`berimbau move %s <step>`, then `berimbau take %[1]s`", c.ID)
	st, ok := b.Step(c.Step)
	if !ok {
		return fmt.Sprintf("step %s is not on flow %s: %s", c.Step, flow.Short(tree), move)
	}
	if why := repoGone(c, b); why != "" {
		return why + ": restore its entry and run `berimbau update`"
	}
	var r *state.Run // the run the card still needs an agent for
	switch {
	case c.Active != nil && (c.Phase == state.Claimed || c.Phase == state.Agent):
		r = c.Active
	case c.Status == state.Interrupted:
		r = c.LastRun
	}
	if r != nil && agentGone(st, *r) {
		return fmt.Sprintf("%s: restore the agent and run `berimbau update`, or %s", noAgent(c.Step, *r), move)
	}
	return ""
}

// agentGone reports whether st no longer has r's agent at r's entry, so r cannot be
// resumed.
func agentGone(st board.Step, r state.Run) bool {
	return r.Entry >= len(st.Agents) || st.Agents[r.Entry].Name != r.Agent
}

func noAgent(step string, r state.Run) string {
	return fmt.Sprintf("step %s has no agent %s at entry %d to resume run %s", step, r.Agent, r.Entry, r.ID)
}

// checkoutHold is HoldFor's rows engine_too_old to flow_outdated: the ones about this
// checkout, which take also refuses on.
func checkoutHold(f FlowFacts) *Hold {
	switch {
	case f.Active != nil && f.Active.MinEngine != "" && board.EngineBelow(f.Engine, f.Active.MinEngine):
		return &Hold{HoldEngineTooOld, fmt.Sprintf("board needs engine ≥ %s: install a newer berimbau: `%s`",
			f.Active.MinEngine, cmp.Or(f.UpgradeCommand, "berimbau upgrade"))}
	case f.Active == nil:
		return &Hold{HoldNoActiveFlow, "no active flow version: run `berimbau update`"}
	case f.Local.Problem == flow.NotGit || f.Local.Problem == flow.Uncommitted:
		return &Hold{HoldFlowUnversioned, "`.berimbau/` is not committed"}
	case f.Local.Problem == flow.Dirty:
		return &Hold{HoldFlowDirty, "`.berimbau/` has uncommitted changes"}
	case f.Local.Tree != f.Active.Tree:
		local, active := flow.Short(f.Local.Tree), flow.Short(f.Active.Tree)
		return &Hold{HoldFlowOutdated, fmt.Sprintf("flow outdated: this checkout's `.berimbau/` is %s, the board runs %s: "+
			"run `berimbau update` if this branch's upstream has %s or a newer flow, or switch to (or merge in) a branch that has %s",
			local, active, active, active)}
	}
	return nil
}

// flowFacts takes the board's active flow from h, the board's history, and reads this
// checkout's from the repo.
func (e *Engine) flowFacts(ctx context.Context, h eventlog.History) (FlowFacts, error) {
	local, err := e.d.Repo.Local(ctx)
	if err != nil {
		return FlowFacts{}, err
	}
	ff := FlowFacts{Active: state.FoldBoard(h).Flow, Local: local, Engine: Version, UpgradeCommand: e.d.UpgradeCommand}
	if e.d.BoardErr == nil {
		ff.Board = e.d.Board
	}
	return ff, nil
}

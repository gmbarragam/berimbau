package engine

import (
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
}

// Hold is a fact about this checkout that keeps a card from reading the board. It ends the card's turn like Nothing and writes no event; it clears itself
// once take, update or upgrade fixes its cause.
//
// It is not a park, flow_changed included: both of that hold's sides are already in
// the log, and a park would need an event to leave awaiting_human and a way back to
// the phase it interrupted (half the exit checks done, say). A hold leaves the phase
// where it is, and one take re-pins the card.
type Hold struct{ Reason, Detail string }

// Why a card is held, in the order HoldFor checks them.
const (
	HoldTakenElsewhere  = "taken_elsewhere"
	HoldNeedsTake       = "needs_take"
	HoldEngineTooOld    = "engine_too_old"
	HoldNoActiveFlow    = "no_active_flow"
	HoldFlowUnversioned = "flow_unversioned"
	HoldFlowDirty       = "flow_dirty"
	HoldFlowOutdated    = "flow_outdated"
	HoldFlowChanged     = "flow_changed"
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
// checkout, or nil. It is pure; a closed card has none.
func HoldFor(c state.Card, env Env) *Hold {
	if c.Phase == state.Closed {
		return nil
	}
	switch valid, elsewhere := c.ConsentFor(env.Checkout); {
	case !valid && elsewhere:
		return &Hold{HoldTakenElsewhere, fmt.Sprintf("taken by %s on %s", c.Consent.By, c.Consent.Machine)}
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
		return &Hold{HoldFlowChanged, fmt.Sprintf("card is on flow %s, the board is on %s: `berimbau take %s` continues on the new flow",
			flow.Short(c.FlowPin), flow.Short(active), c.ID)}
	}
	return nil
}

// checkoutHold is HoldFor's rows engine_too_old to flow_outdated: the ones about this
// checkout, which take also refuses on.
func checkoutHold(f FlowFacts) *Hold {
	switch {
	case f.Active != nil && f.Active.MinEngine != "" && board.EngineBelow(f.Engine, f.Active.MinEngine):
		return &Hold{HoldEngineTooOld, fmt.Sprintf("board needs engine ≥ %s: install a newer berimbau", f.Active.MinEngine)}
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

// flowFacts reads the board's active flow from l and this checkout's from the repo.
func (e *Engine) flowFacts(ctx context.Context, l *eventlog.Log) (FlowFacts, error) {
	h, err := l.LoadBoard(ctx)
	if err != nil {
		return FlowFacts{}, err
	}
	local, err := e.d.Repo.Local(ctx)
	if err != nil {
		return FlowFacts{}, err
	}
	return FlowFacts{Active: state.FoldBoard(h).Flow, Local: local, Engine: Version}, nil
}

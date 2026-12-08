package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"berimbau/internal/board"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/state"
)

// UpdateReport is what update planned, showed and did.
type UpdateReport struct {
	Plan      flow.Plan
	Diff      string // Plan.From → Plan.To
	MinEngine string // min_engine of board.toml at Plan.To; "" = none
	TooOld    bool   // this engine is below MinEngine
	Declined  bool
	Event     string   // the flow_version_set written; "" when none
	Pinned    []string // open cards taken on another flow than the active one
}

// Update brings this checkout and the board's active flow to the upstream's .berimbau/
// (flow.PlanUpdate), under the project lock. confirm sees the plan, its diff and its
// min_engine before anything changes: false declines, an error refuses.
func (e *Engine) Update(ctx context.Context, confirm func(UpdateReport) (bool, error)) (UpdateReport, error) {
	unlock, err := e.lock(e.d.LockWait)
	if err != nil {
		return UpdateReport{}, err
	}
	defer unlock()
	repo, l := e.d.Repo, e.log()
	f, after, err := e.updateFacts(ctx, l)
	if err != nil {
		return UpdateReport{}, err
	}
	rep := UpdateReport{Plan: flow.PlanUpdate(f)}
	switch rep.Plan.Action {
	case flow.Refuse:
		return rep, errors.New(rep.Plan.Reason)
	case flow.None:
		return rep, nil
	}
	if rep.Diff, err = repo.Diff(ctx, rep.Plan.From, rep.Plan.To); err != nil {
		return rep, err
	}
	data, err := repo.File(ctx, rep.Plan.To, "board.toml")
	if err == nil {
		rep.MinEngine, err = board.MinEngine(data)
	}
	if err != nil {
		return rep, fmt.Errorf("board.toml of flow %s: %w", flow.Short(rep.Plan.To), err)
	}
	rep.TooOld = rep.MinEngine != "" && board.EngineBelow(Version, rep.MinEngine)
	ok, err := confirm(rep)
	if err != nil {
		return rep, err
	}
	if !ok {
		rep.Declined = true
		return rep, nil
	}

	// The fast-forward comes before the publish, so the active version is always a tree
	// that a clean checkout has reached. A crash between them leaves cards held
	// flow_outdated, and a rerun plans a publish with no pull.
	if rep.Plan.FastForward {
		if err := repo.FastForward(ctx); err != nil {
			return rep, err
		}
	}
	local, err := repo.Local(ctx)
	if err != nil {
		return rep, err
	}
	if local.Problem != "" || local.Tree != f.Up.Tree {
		return rep, errors.New("local `.berimbau/` differs from upstream after the fast-forward")
	}
	if rep.Plan.Action == flow.Publish {
		if rep.Event, err = e.publish(ctx, l, local, after, f, rep.MinEngine); err != nil {
			return rep, err
		}
	}
	rep.Pinned, err = e.pinnedElsewhere(ctx, l, f.Up.Tree)
	return rep, err
}

// updateFacts reads what PlanUpdate decides on, and the last board event id. A local
// problem refuses before anything else, so it fetches nothing.
func (e *Engine) updateFacts(ctx context.Context, l *eventlog.Log) (f flow.Facts, lastBoard string, err error) {
	repo := e.d.Repo
	h, err := l.LoadBoard(ctx)
	if err != nil {
		return f, "", err
	}
	if n := len(h.Records); n > 0 {
		lastBoard = h.Records[n-1].ID
	}
	active := state.FoldBoard(h).Flow
	if active != nil {
		f.Active = flow.Ref{Commit: active.Commit, Tree: active.Tree}
	}
	if f.Local, err = repo.Local(ctx); err != nil || f.Local.Problem != "" {
		return f, lastBoard, err
	}
	if err = repo.Fetch(ctx); err != nil {
		return f, "", err
	}
	if f.Up, err = repo.Upstream(ctx); err != nil {
		return f, "", err
	}
	if f.LocalBehind = f.Local.Commit == f.Up.Commit; !f.LocalBehind {
		if f.LocalBehind, err = repo.IsAncestor(ctx, f.Local.Commit, f.Up.Commit); err != nil {
			return f, "", err
		}
	}
	if active != nil {
		if f.ActiveBehind, err = repo.IsAncestor(ctx, active.Commit, f.Up.Commit); err != nil {
			return f, "", err
		}
	}
	return f, lastBoard, nil
}

// publish writes flow_version_set for the upstream tree on top of the active one, then
// refolds the board: when another update's set won, this one is ignored. The id is
// minted right before the write, so a set that lands first nearly always has the
// lower id.
func (e *Engine) publish(ctx context.Context, l *eventlog.Log, local flow.Local, after string, f flow.Facts, minEngine string) (string, error) {
	e.at("before flow_version_set")
	w := e.writerOn(local)
	d := event.FlowVersionSetData{Tree: f.Up.Tree, Commit: f.Up.Commit, Prev: f.Active.Tree, MinEngine: minEngine}
	ev := w.NewEvent("", after, event.FlowVersionSet, "", nil, d, nil)
	if err := w.Append(ctx, ev); err != nil {
		return "", err
	}
	h, err := l.LoadBoard(ctx)
	if err != nil {
		return "", err
	}
	switch b := state.FoldBoard(h); {
	case b.Flow != nil && b.Flow.Event == ev.ID:
		return ev.ID, nil
	case b.Flow != nil:
		return "", fmt.Errorf("flow %s was set by %s first: run `berimbau update` again", flow.Short(b.Flow.Tree), b.Flow.By)
	default:
		return "", fmt.Errorf("flow_version_set %s was ignored: %s", ev.ID, strings.Join(b.Warnings, "; "))
	}
}

// pinnedElsewhere lists the open cards taken on a flow other than tree.
func (e *Engine) pinnedElsewhere(ctx context.Context, l *eventlog.Log, tree string) ([]string, error) {
	hs, err := l.LoadAll(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, h := range hs {
		if c := state.Fold(h); c.Phase != state.Closed && c.Consent != nil && c.FlowPin != tree {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

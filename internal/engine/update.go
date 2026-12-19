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
	Moved     []string // cards re-pinned to the new flow
	Pinned    []string // open cards still taken on another flow than the active one
	// Why says, by card id, why a Pinned card was not moved and what to do.
	Why map[string]string
	// Leaves is what the person sees before answering: the open cards of this checkout
	// the new flow cannot carry (their step or their run's agent is gone), one line each.
	Leaves []string
}

// leaves lists, before anything changes, the consented open cards that the flow at
// tree (board.toml data) leaves without their step or their run's agent.
func (e *Engine) leaves(ctx context.Context, l *eventlog.Log, data []byte, tree string) ([]string, error) {
	b, err := board.Parse(data)
	if err != nil {
		return nil, nil // repin says so once the flow is active
	}
	_, cards, err := foldedSnapshot(ctx, l, e.d.Memo)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, fc := range cards {
		c := fc.Card
		if c.Phase == state.Closed || c.Consent == nil || c.FlowPin == tree || c.NewerEvent != "" {
			continue
		}
		if gone := uncarried(c, b, tree); gone != "" {
			out = append(out, fmt.Sprintf("card %s would stay on its flow: %s", c.ID, gone))
		}
	}
	return out, nil
}

// Update brings this checkout and the board's active flow to the upstream's .berimbau/
// (flow.PlanUpdate), under the project lock, then moves to it the cards of this
// checkout that it can (repin). confirm sees the plan, its diff and its min_engine
// before anything changes: false declines, an error refuses.
func (e *Engine) Update(ctx context.Context, confirm func(UpdateReport) (bool, error)) (UpdateReport, error) {
	unlock, err := e.commandLock(ctx)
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
	if rep.Leaves, err = e.leaves(ctx, l, data, rep.Plan.To); err != nil {
		return rep, err
	}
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
	err = e.repin(ctx, l, local, data, &rep)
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
	// upstream.json only feeds status and inbox: failing to write it fails no update.
	_ = e.upstreamFetched()
	if f.Up, err = repo.Upstream(ctx); err != nil {
		return f, "", err
	}
	if f.LocalBehind = f.Local.Commit == f.Up.Commit; !f.LocalBehind {
		if f.LocalBehind, err = repo.IsAncestor(ctx, f.Local.Commit, f.Up.Commit); err != nil {
			return f, "", err
		}
	}
	if active != nil {
		// An unknown commit is no ancestor, not even of itself.
		known, err := repo.IsAncestor(ctx, active.Commit, active.Commit)
		if err != nil {
			return f, "", err
		}
		if f.ActiveGone = !known; f.ActiveGone {
			return f, lastBoard, nil
		}
		if f.ActiveBehind, err = repo.IsAncestor(ctx, active.Commit, f.Up.Commit); err != nil {
			return f, "", err
		}
		if f.UpBehind, err = repo.IsAncestor(ctx, f.Up.Commit, active.Commit); err != nil {
			return f, "", err
		}
	}
	return f, lastBoard, nil
}

// publish writes flow_version_set for the upstream tree on top of the active one, then
// refolds the board: when another update's set won, this one is ignored. The id is
// minted right before the write, so a set that lands first nearly always has the
// lower id. after is the last board event id; a board's first set, with none, goes
// past every id on the board.
func (e *Engine) publish(ctx context.Context, l *eventlog.Log, local flow.Local, after string, f flow.Facts, minEngine string) (string, error) {
	e.at("before flow_version_set")
	if after == "" {
		var err error
		if after, err = l.Newest(ctx); err != nil {
			return "", err
		}
	}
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

// repin moves each open card this checkout already consented to onto rep.Plan.To, the
// flow update just published or pulled, and says of every other consented card why it
// stays. The confirmation of the diff is the person's decision. data is that flow's
// board.toml: e.d.Board was loaded before the fast-forward. The caller holds the lock.
// A card it fails to write stays, and does not fail the update: the flow is published.
func (e *Engine) repin(ctx context.Context, l *eventlog.Log, local flow.Local, data []byte, rep *UpdateReport) error {
	tree := rep.Plan.To
	boardHist, hs, err := foldedSnapshot(ctx, l, e.d.Memo)
	if err != nil {
		return err
	}
	ff, err := e.flowFacts(ctx, boardHist)
	if err != nil {
		return err
	}
	b, boardErr := board.Parse(data)
	w := e.writerOn(local) // the person: the fold takes a consent from nobody else
	rep.Why = map[string]string{}
	for _, fc := range hs {
		c := fc.Card
		if c.Phase == state.Closed || c.Consent == nil || c.FlowPin == tree {
			continue
		}
		why, gone, moved := e.mayNotMove(c, ff), uncarried(c, b, tree), false
		if c.NewerEvent != "" {
			gone = "" // it says to move the card, which is refused
		}
		switch {
		case why != "" && gone != "":
			why += "; also " + gone
		case why != "":
		case boardErr != nil:
			why = fmt.Sprintf("board.toml of flow %s cannot be read (%v): fix it, commit and run `berimbau update`", flow.Short(tree), boardErr)
		case gone != "":
			why = gone
		default:
			moved, why = e.moveTo(ctx, w, c, tree)
		}
		switch {
		case moved:
			rep.Moved = append(rep.Moved, c.ID)
		case why != "":
			rep.Pinned = append(rep.Pinned, c.ID)
			rep.Why[c.ID] = why
		}
	}
	return nil
}

// mayNotMove is why update must leave c, whatever the new flow holds, or "". It is
// narrower than take: update never creates or transfers a consent, moves nobody else's
// card and un-stops none.
func (e *Engine) mayNotMove(c state.Card, ff FlowFacts) string {
	take := fmt.Sprintf("`berimbau take %s`", c.ID)
	switch valid, elsewhere := c.ConsentFor(e.d.Actor.Checkout); {
	case c.NewerEvent != "":
		return state.NewerMessage
	case !valid && elsewhere:
		return fmt.Sprintf("taken by %s on %s in another checkout: %s there, or here to run it here", c.Consent.By, c.Consent.Machine, take)
	case !valid:
		return fmt.Sprintf("the consent for one step ended with it: %s for step %s", take, c.Step)
	}
	if owner := c.EffectiveOwner(); owner != "" && !state.SameLogin(owner, e.d.Actor.ID) {
		return fmt.Sprintf("%s owns it: %s if you mean to run it", owner, take)
	}
	if c.Status == state.Stopped {
		return fmt.Sprintf("it is stopped: %s un-stops it on the new flow", take)
	}
	if h := checkoutHold(ff); h != nil {
		return fmt.Sprintf("%s, then %s", h.Detail, take)
	}
	return ""
}

// moveTo writes the taken that renews c's consent on tree with the scope it has, and
// reports whether the fold accepted it. why says what keeps c on another flow; it is ""
// when c moved, and when someone else's take already pinned it to tree.
func (e *Engine) moveTo(ctx context.Context, w *eventlog.Log, c state.Card, tree string) (moved bool, why string) {
	e.at("before update take")
	d := event.TakenData{Scope: c.Consent.Scope, Flow: tree, Epoch: c.Epoch, Renew: true}
	ev := w.NewEvent(c.ID, c.Head, event.Taken, c.Step, nil, d, nil)
	err := w.Append(ctx, ev)
	var h eventlog.History
	if err == nil {
		h, err = w.Load(ctx, c.ID)
	}
	if err != nil {
		return false, fmt.Sprintf("the take failed (%v): `berimbau take %s`", err, c.ID)
	}
	after := state.Replay(h, func(_, _ state.Card, r eventlog.Record) { moved = moved || r.ID == ev.ID })
	if moved || after.FlowPin == tree {
		return moved, ""
	}
	return false, fmt.Sprintf("the take was ignored (%s): `berimbau take %s`", strings.Join(after.Warnings, "; "), c.ID)
}

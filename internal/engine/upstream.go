package engine

// Whether the board's flow is behind the upstream's .berimbau/. serve fetches and
// records what it saw; status and inbox read that record and local refs, never the
// network. Nothing here pulls, moves the board or writes a board event.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"berimbau/internal/atomicfile"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/notify"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// fetchTimeout is the longest FetchUpstream waits for the remote.
const fetchTimeout = 30 * time.Second

// flowBehindKind is the inbox item's kind and reason.
const flowBehindKind = string(event.FlowBehind)

// FlowBehind says the upstream's .berimbau/ has changes the active flow lacks. It is
// computed, never stored.
type FlowBehind struct {
	Upstream string `json:"upstream"` // "remote/branch"
	Tree     string `json:"tree"`     // the upstream's .berimbau/ tree
	Commits  int    `json:"commits"`  // commits from the active one that change .berimbau/
}

// Line is how status and inbox say it.
func (f FlowBehind) Line() string {
	what := "commits change"
	if f.Commits == 1 {
		what = "commit changes"
	}
	return fmt.Sprintf("flow behind %s: %d %s .berimbau/; run berimbau update", f.Upstream, f.Commits, what)
}

// FetchFailure says serve's last fetch failed.
type FetchFailure struct {
	Upstream string
	Worked   stamp.Wall // the last fetch that worked; zero when none has
}

// upstreamState is runs/upstream.json: what this checkout last saw of the upstream.
type upstreamState struct {
	By      string     `json:"by"`      // the identity serve ran as
	Fetched stamp.Wall `json:"fetched"` // the last fetch that worked
	Failed  bool       `json:"failed"`  // the last fetch failed
	Tree    string     `json:"tree"`    // the upstream tree last seen behind; "" when not behind
	Since   string     `json:"since"`   // an id minted when Tree was first seen
}

func (e *Engine) upstreamFile() string { return filepath.Join(runsDir(e.d.Root), "upstream.json") }

// readUpstream is upstream.json; found is false, and s zero, when it is missing or
// does not read. It never fails the command that asks.
func (e *Engine) readUpstream() (s upstreamState, found bool) {
	data, err := os.ReadFile(e.upstreamFile())
	if err != nil || json.Unmarshal(data, &s) != nil {
		return upstreamState{}, false
	}
	return s, true
}

func (e *Engine) writeUpstream(s upstreamState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(runsDir(e.d.Root), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(e.upstreamFile(), append(data, '\n'), 0o644)
}

// upstreamFetched records, in an existing upstream.json, that a fetch just worked.
func (e *Engine) upstreamFetched() error {
	s, found := e.readUpstream()
	if !found {
		return nil
	}
	s.Fetched, s.Failed = stamp.Of(e.d.Clock.Now()), false
	return e.writeUpstream(s)
}

// flowBehind is how far the active flow of board is behind the upstream as last
// fetched, nil when it is not: no upstream, no active flow, the same tree, or an
// active commit the upstream does not descend from. It runs local git only, and a git
// error is nil: the upstream may have no .berimbau/.
func (e *Engine) flowBehind(ctx context.Context, board eventlog.History) *FlowBehind {
	repo := e.d.Repo
	name, err := repo.UpstreamName(ctx)
	if err != nil || name == "" {
		return nil
	}
	active := state.FoldBoard(board).Flow
	if active == nil {
		return nil
	}
	up, err := repo.Upstream(ctx)
	if err != nil || up.Tree == active.Tree {
		return nil
	}
	if ok, err := repo.IsAncestor(ctx, active.Commit, up.Commit); err != nil || !ok {
		return nil
	}
	n, err := repo.Commits(ctx, active.Commit, up.Commit)
	if err != nil {
		return nil
	}
	return &FlowBehind{Upstream: name, Tree: up.Tree, Commits: n}
}

// fetchFailure is nil unless serve's last fetch failed.
func (e *Engine) fetchFailure(ctx context.Context) *FetchFailure {
	s, _ := e.readUpstream()
	if !s.Failed {
		return nil
	}
	name, err := e.d.Repo.UpstreamName(ctx)
	if err != nil || name == "" {
		return nil
	}
	return &FetchFailure{Upstream: name, Worked: s.Fetched}
}

// FetchUpstream fetches the upstream's refs and records what it saw in upstream.json.
// Nothing without an upstream. It holds no project lock: a slow remote must not stop
// a command. A failed fetch is recorded too, and returned.
func (e *Engine) FetchUpstream(ctx context.Context) error {
	name, err := e.d.Repo.UpstreamName(ctx)
	if err != nil || name == "" {
		return err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	fetchErr := e.d.Repo.Fetch(fetchCtx)
	if ctx.Err() != nil {
		return ctx.Err() // serve is ending: that is no failure of the remote
	}
	board, err := e.log().LoadBoard(ctx)
	if err != nil {
		return errors.Join(fetchErr, err)
	}
	behind := e.flowBehind(ctx, board)
	// Read after the fetch, so an update that ran during it is not undone.
	s, _ := e.readUpstream()
	s.By, s.Failed = e.d.Config.Identity, fetchErr != nil
	if fetchErr == nil {
		s.Fetched = stamp.Of(e.d.Clock.Now())
	}
	switch {
	case behind == nil:
		s.Tree, s.Since = "", ""
	case behind.Tree != s.Tree:
		s.Tree, s.Since = behind.Tree, e.d.IDs.New("")
	}
	return errors.Join(fetchErr, e.writeUpstream(s))
}

// flowBehindItem is the inbox item about the board's flow, when serve saw it behind
// while running as me.
func (e *Engine) flowBehindItem(ctx context.Context, board eventlog.History) (InboxItem, bool) {
	s, _ := e.readUpstream()
	if s.Tree == "" || !state.SameLogin(s.By, e.d.Config.Identity) {
		return InboxItem{}, false
	}
	behind := e.flowBehind(ctx, board)
	if behind == nil || behind.Tree != s.Tree {
		return InboxItem{}, false
	}
	it := InboxItem{Kind: flowBehindKind, Reason: flowBehindKind, Detail: behind.Line(), Since: s.Since}
	if at, err := ids.Time(s.Since); err == nil {
		it.At = stamp.Of(at)
	}
	return it, true
}

// NotifyFlowBehind tells the notifiers, at most once per upstream tree, that the flow
// is behind. Unlike Notify it sends on a first pass: this is how things are now, not
// history. Its event is never written to the store.
func (e *Engine) NotifyFlowBehind(ctx context.Context) (warnings []string, err error) {
	var wanting []delivery
	for _, n := range e.d.Config.Notifiers {
		if n.Wants(event.FlowBehind) {
			wanting = append(wanting, delivery{n, "board"})
		}
	}
	if len(wanting) == 0 {
		return nil, nil
	}
	board, err := e.log().LoadBoard(ctx)
	if err != nil {
		return nil, err
	}
	behind := e.flowBehind(ctx, board)
	if behind == nil {
		return nil, nil
	}
	dir := notifyDir(e.d.Root)
	unlock, err := lock(filepath.Join(dir, ".lock"), 0)
	if errors.Is(err, errLockHeld) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer unlock()
	told := filepath.Join(dir, "flow-behind")
	last, err := os.ReadFile(told)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if strings.TrimSpace(string(last)) == behind.Tree {
		return nil, nil
	}
	id := ""
	if s, _ := e.readUpstream(); s.Tree == behind.Tree {
		id = s.Since
	}
	if id == "" { // someone else fetched: serve has not recorded this tree
		id = e.d.IDs.New("")
	}
	data, err := json.Marshal(behind)
	if err != nil {
		return nil, err
	}
	d := candidate{Record: eventlog.Record{Event: event.Event{
		ID: id, TS: stamp.Of(e.d.Clock.Now()), Kind: event.FlowBehind,
		Actor:  event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: e.d.Actor.Machine, Checkout: e.d.Actor.Checkout},
		Engine: Version, Data: data,
	}}}
	if err := atomicfile.Write(told, []byte(behind.Tree+"\n"), 0o600); err != nil {
		return nil, err
	}
	for _, s := range wanting {
		if err := notify.Run(s.n, d.payload(s)); err != nil {
			warnings = append(warnings, e.notifyFailed(dir, s.n.Name, id, err))
		}
	}
	return warnings, nil
}

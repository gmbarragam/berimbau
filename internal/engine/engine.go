// Package engine runs the board: the CLI commands that write one event each, and tick.
// Every write happens under the project lock, after a fold of the card.
package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/proc"
	"berimbau/internal/spantrace"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// Version and Commit are set at build time with
// -ldflags "-X berimbau/internal/engine.Version=… -X berimbau/internal/engine.Commit=…".
// A release is "X.Y.Z"; a build of a later commit of main is "X.Y.Z-N-gCOMMIT", N
// commits after it (git describe without the v); board.EngineBelow orders both. A plain
// go build is "dev", which meets any min_engine.
var (
	Version = "dev"
	Commit  = "unknown"
)

// Signaler stops this checkout's live run once a stop, cancel or move is in the log
// (the event first, the signal second).
type Signaler interface {
	Signal(card string, run state.Run) error
}

type Deps struct {
	Pages      store.Pages
	IDs        ids.IDGen
	Clock      ids.Clock
	Repo       flow.Repo // the git checkout that holds Root/.berimbau
	Config     *config.Config
	Root       string        // the project: the directory holding .berimbau/
	Board      *board.Board  // never nil: board.Unloaded(Root) when board.toml does not load
	BoardErr   error         // why the real board did not load; nil when it did. New, Move and Tick refuse with it
	Actor      event.Actor   // who runs commands; tick writes as the engine there. Open sets Actor.Checkout
	Supervisor []string      // the command that is `berimbau __run`; tick appends the run directory
	Signaler   Signaler      // nil: the run's supervisor, through supervise.Signal
	LockWait   time.Duration // how long a command waits for the project lock; 0 means 15 s
	Machine    *Machine      // nil: this checkout's wip is its own, with no launch lock
	MaxWIP     int           // the board's cap from boards.toml; 0 means none
	Released   func()        // called when a command frees the project lock; nil: nothing
	Paused     bool          // boards.toml pauses this board: it starts nothing new
	// Memo is what this process read of Pages before; nil: every read is whole.
	Memo *eventlog.Memo
	// Closed is the local file of folded closed cards; nil: closed cards are read like the others.
	Closed *eventlog.Closed
	// CanRun keeps what the runners said this machine can run; nil: a private one.
	CanRun *CanRun
	// UpgradeCommand is what the engine_too_old hold tells a person to run; empty
	// means `berimbau upgrade`.
	UpgradeCommand string
}

// Machine is what a board shares with the others on this machine. WIP is the capacity
// of the whole machine, in weight units; Elsewhere counts what the other registered
// boards use, and a tick calls it once, under the launch lock at LockPath.
type Machine struct {
	WIP       int
	LockPath  string
	Elsewhere func(ctx context.Context) (int, error)
	// Err is set when the machine's config did not load: the capacity is unknown, so
	// nothing launches.
	Err error
}

type Engine struct {
	d      Deps
	hook   func(point string) // tests: crash injection and interleavings
	noLock bool               // tests: several engines at once
	// lastTick is the last tick this engine ran; tests read its lock hold times.
	lastTick *ticker
}

func Open(d Deps) *Engine {
	if d.LockWait == 0 {
		d.LockWait = 15 * time.Second
	}
	if d.Signaler == nil {
		d.Signaler = supervisors{runs: runsDir(d.Root)}
	}
	d.Actor.Checkout = checkoutID(d.Actor.Machine, d.Root)
	if d.CanRun == nil {
		d.CanRun = NewCanRun(nil)
	}
	return &Engine{d: d}
}

// Me is config.identity, whose inbox this is.
func (e *Engine) Me() string { return e.d.Config.Identity }

// Paused reports whether boards.toml pauses this board.
func (e *Engine) Paused() bool { return e.d.Paused }

// Workspace is the directory the workspace hook prepared for card in this checkout, ""
// when there is none.
func (e *Engine) Workspace(card string) (string, error) {
	return readWorkspace(runsDir(e.d.Root), card)
}

// checkoutID names the checkout at root on this machine. It is derived, not stored, so
// it survives a wiped runs directory; two checkouts that share a store under one
// machine name still get different ids.
func checkoutID(machine, root string) string {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	sum := sha256.Sum256([]byte(machine + "\x00" + root))
	return hex.EncodeToString(sum[:8])
}

// View is a card with its hold in this checkout, the progress.json of its active run
// when that run is in this checkout, and, from Card, the log it was folded from.
type View struct {
	Card     state.Card
	Hold     *Hold
	Mine     bool            // taken here: the consent is valid in this checkout
	RunsHere bool            // running, with the active run in this checkout
	Progress json.RawMessage // a JSON object, or nil
	// Containment is "on" or "off (<reason>)" for the active run here, from its
	// proc.json; empty when there is none.
	Containment string
	Records     []eventlog.Record
	Skipped     []eventlog.Skip
	// ReservedSince is when the card began to hold newer cards back in this checkout.
	// Only Overview sets it, on at most one card.
	ReservedSince *stamp.Wall
	// Short is the shortest prefix of the card's id that no other card of the board
	// shares, of at least shortID runes. ShortOfRoom is an idle card with no hold that
	// waits for room here. Only Overview sets them.
	Short       string
	ShortOfRoom bool
	// AutoTakeable is a free card that a tick here takes under auto_take once it fits.
	AutoTakeable bool
	// NotYours is auto_take on here and leaving a free card because it has no effective
	// owner and someone else created it.
	NotYours bool
	Repo     string // the card's repository, only on a board with more than one
}

// view is c as Status and Card show it. It reads the run directory and writes nothing.
func (e *Engine) view(c state.Card, env Env) View {
	v := View{Card: c, Hold: e.holdOf(c, env), NotYours: e.notYours(c, env.Flow)}
	v.Mine, _ = c.ConsentFor(e.d.Actor.Checkout)
	if b := e.d.Board; len(b.Repos.ByName) > 1 {
		v.Repo, _, _ = b.Repo(c.Repo)
	}
	v.AutoTakeable = !e.d.Paused && e.autoTakes(c, env.Flow) && e.weight(c.Step) <= e.wip() &&
		(v.Hold == nil || v.Hold.Reason != HoldCannotRun)
	if r := c.Active; r != nil && r.Checkout == e.d.Actor.Checkout {
		v.RunsHere = c.Status == state.Running
		dir := filepath.Join(runsDir(e.d.Root), c.ID, r.ID)
		v.Progress = contract.ReadProgress(dir)
		if p, err := contract.ReadProc(dir); err == nil {
			v.Containment = "on"
			if p.Cgroup == "" {
				v.Containment = "off (" + cmp.Or(p.ContainOff, "not recorded") + ")"
			}
		}
	}
	return v
}

// HasActiveFlow reports whether the board has an active flow version, which Take needs.
// New does not ask: add does, before it creates a card nobody could take.
func (e *Engine) HasActiveFlow(ctx context.Context) (bool, error) {
	h, err := e.log().LoadBoard(ctx)
	if err != nil {
		return false, err
	}
	return state.FoldBoard(h).Flow != nil, nil
}

// New creates a card in the board's first step, in its default repository.
func (e *Engine) New(ctx context.Context, title, body string) (state.Card, error) {
	return e.NewIn(ctx, title, body, "")
}

// NewIn is New in the repository repo of the board's [repos]; "" is the default. The
// event records the name, so changing the default later moves no card.
func (e *Engine) NewIn(ctx context.Context, title, body, repo string) (state.Card, error) {
	if err := e.loaded(); err != nil {
		return state.Card{}, err
	}
	name, title, err := e.newCard(title, repo)
	if err != nil {
		return state.Card{}, err
	}
	unlock, err := e.commandLock(ctx)
	if err != nil {
		return state.Card{}, err
	}
	defer unlock()
	l := e.writer(ctx)
	ev, err := e.cardCreated(ctx, l, title, body, name, "")
	if err != nil {
		return state.Card{}, err
	}
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, err
	}
	return e.fold(ctx, l, ev.Card)
}

// NewKeyed is NewIn under the caller's key: one key names one card, so a caller that
// does not know whether its first call landed calls again. existed means the card was
// there, or its reservation was and this call finished it: title, body and repo are then
// not read, not even to refuse them.
func (e *Engine) NewKeyed(ctx context.Context, title, body, repo, key string) (c state.Card, existed bool, err error) {
	if err := e.loaded(); err != nil {
		return state.Card{}, false, err
	}
	if err := page.CallerText("key", "key", key); err != nil {
		return state.Card{}, false, err
	}
	unlock, err := e.commandLock(ctx)
	if err != nil {
		return state.Card{}, false, err
	}
	defer unlock()
	l := e.writer(ctx)
	ev, found, err := l.Reserved(ctx, key)
	switch {
	case err != nil:
		return state.Card{}, false, err
	case found:
		return e.finishKeyed(ctx, l, ev)
	}
	// A store copy-store moved has the cards and not their keys/ pages.
	hs, err := l.LoadAll(ctx)
	if err != nil {
		return state.Card{}, false, err
	}
	for _, h := range hs {
		if c := state.Fold(h); c.Key == key {
			return c, true, nil
		}
	}
	name, title, err := e.newCard(title, repo)
	if err != nil {
		return state.Card{}, false, err
	}
	if ev, err = e.cardCreated(ctx, l, title, body, name, key); err != nil {
		return state.Card{}, false, err
	}
	e.at("before reserve")
	created, err := l.Reserve(ctx, ev)
	if err != nil {
		return state.Card{}, false, err
	}
	if !created {
		// Another checkout reserved the key since the look above.
		switch ev, found, err = l.Reserved(ctx, key); {
		case err != nil:
			return state.Card{}, false, err
		case !found:
			return state.Card{}, false, fmt.Errorf("key %q is reserved and its reservation cannot be read: try again", key)
		}
		return e.finishKeyed(ctx, l, ev)
	}
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, false, err
	}
	c, err = e.fold(ctx, l, ev.Card)
	return c, false, err
}

// finishKeyed appends the reserved event, which is a no-op when it landed and ends the
// add of a caller that died in between.
func (e *Engine) finishKeyed(ctx context.Context, l *eventlog.Log, ev event.Event) (state.Card, bool, error) {
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, false, err
	}
	c, err := e.fold(ctx, l, ev.Card)
	return c, true, err
}

// newCard checks what a new card needs: the repository's name on the board and the
// trimmed title.
func (e *Engine) newCard(title, repo string) (name, trimmed string, err error) {
	name, _, ok := e.d.Board.Repo(repo)
	switch {
	case !ok && len(e.d.Board.Repos.ByName) == 0:
		return "", "", fmt.Errorf("repository %q: board.toml has no [repos]", repo)
	case !ok:
		return "", "", fmt.Errorf("repository %q is not in board.toml (repositories: %s)", repo,
			strings.Join(slices.Sorted(maps.Keys(e.d.Board.Repos.ByName)), ", "))
	}
	if trimmed = strings.TrimSpace(title); trimmed == "" {
		return "", "", fmt.Errorf("a card needs a title")
	}
	return name, trimmed, nil
}

// cardCreated builds the event of a new card in the board's first step.
func (e *Engine) cardCreated(ctx context.Context, l *eventlog.Log, title, body, repo, key string) (event.Event, error) {
	first := e.d.Board.Steps[0]
	text := map[string]string{"title": title}
	if body != "" {
		text["body"] = body
	}
	// Past every id on the board, so a clock that stepped back since an earlier `add`
	// cannot sort this card before an older one.
	newest, err := l.Newest(ctx)
	if err != nil {
		return event.Event{}, err
	}
	return l.NewEvent("", newest, event.CardCreated, first.ID, nil, event.CardCreatedData{Step: first.ID, StepOwner: first.Owner, Role: first.Role, Repo: repo, Key: key}, text), nil
}

// Move sends the card to a step, re-entering it when it is the card's own step. It
// bypasses gates, except that only its owner moves a card out of an owned gate.
func (e *Engine) Move(ctx context.Context, ref, to, reason string) (state.Card, error) {
	if err := e.loaded(); err != nil {
		return state.Card{}, err
	}
	st, ok := e.d.Board.Step(to)
	if !ok {
		return state.Card{}, fmt.Errorf("no step %q in the board (steps: %s)", to, strings.Join(e.d.Board.StepIDs(), ", "))
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		if c.AtGate() {
			if err := e.mayDecide(c); err != nil {
				return event.Event{}, err
			}
		}
		d := event.MovedData{From: c.Step, To: to, StepOwner: st.Owner, Role: st.Role}
		return l.NewEvent(c.ID, c.Head, event.Moved, to, nil, d, reasonText(reason)), nil
	})
}

// Stop pauses the card in its step; `move` resumes it.
func (e *Engine) Stop(ctx context.Context, ref, reason string) (state.Card, error) {
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		switch c.Status {
		case state.Stopped, state.Failed, state.Done:
			return event.Event{}, fmt.Errorf("card %s is %s: nothing to stop", c.ID, c.Status)
		}
		run := activeRun(c)
		return l.NewEvent(c.ID, c.Head, event.Stopped, c.Step, run, event.StoppedData{Run: run}, reasonText(reason)), nil
	})
}

// Cancel closes the card for good.
func (e *Engine) Cancel(ctx context.Context, ref, reason string) (state.Card, error) {
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		run := activeRun(c)
		return l.NewEvent(c.ID, c.Head, event.Cancelled, c.Step, run, event.CancelledData{Run: run}, reasonText(reason)), nil
	})
}

// Status folds every card, in id order, with its hold here. The views carry no records.
func (e *Engine) Status(ctx context.Context) ([]View, error) {
	views, _, _, err := e.status(ctx)
	return views, err
}

// status is Status with the Env the holds were read from and the board's history.
func (e *Engine) status(ctx context.Context) ([]View, Env, eventlog.History, error) {
	board, cards, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return nil, Env{}, eventlog.History{}, err
	}
	env, err := e.holdEnv(ctx, board)
	if err != nil {
		return nil, Env{}, eventlog.History{}, err
	}
	return e.viewsOf(ctx, cards, env), env, board, nil
}

// viewsOf is every card of a snapshot with its hold in env.
func (e *Engine) viewsOf(ctx context.Context, cards []foldedCard, env Env) []View {
	_, sp := spantrace.Start(ctx, spantrace.Fold)
	defer sp.End()
	views := make([]View, len(cards))
	events := 0
	for i, c := range cards {
		views[i] = e.view(c.Card, env)
		events += len(c.Records)
	}
	sp.Add(spantrace.Events, int64(events))
	return views
}

func takenHere(views []View) []View {
	return slices.DeleteFunc(views, func(v View) bool { return !v.Mine })
}

// Overview is what `status` shows: the cards, and how many of this checkout's WIP
// weight units are used. Weightless counts the cards that run or check here in a step of
// weight 0, which Used leaves out. Name is the project directory's, and Now is when it
// was read.
type Overview struct {
	Cards      []View
	Used, WIP  int
	Weightless int
	Name       string
	Now        stamp.Wall
	Paused     bool
	// FlowBehind and FetchFailed are nil when there is nothing to say (upstream.go).
	FlowBehind  *FlowBehind
	FetchFailed *FetchFailure
}

// Overview is Status, or Status limited to the cards taken in this checkout when mine, with the capacity and the reservation. Used
// and Weightless count every card of the board either way, and so does the choice of the
// reserver. It writes nothing.
func (e *Engine) Overview(ctx context.Context, mine bool) (Overview, error) {
	views, env, board, err := e.status(ctx)
	if err != nil {
		return Overview{}, err
	}
	return e.overviewOf(ctx, views, env, board, mine), nil
}

// overviewOf is Overview from a snapshot already read; it fills views' Short and
// reservation in place.
func (e *Engine) overviewOf(ctx context.Context, views []View, env Env, board eventlog.History, mine bool) Overview {
	root := e.d.Root
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	o := Overview{WIP: e.wip(), Name: filepath.Base(root), Now: stamp.Of(e.d.Clock.Now()), Paused: e.d.Paused}
	t := &ticker{e: e, runs: runsDir(e.d.Root), flow: env.Flow}
	ids := make([]string, len(views))
	for i, v := range views {
		s := t.slotOnDisk(v.Card)
		o.Used += s.units
		if s.kind != noSlot && s.units == 0 {
			o.Weightless++
		}
		ids[i] = v.Card.ID
	}
	// Over every card, before the mine filter: a hidden card makes a prefix ambiguous too.
	for i, short := range shortIDs(ids) {
		views[i].Short = short
	}
	e.markReserver(views)
	if mine {
		views = takenHere(views)
	}
	o.Cards = views
	o.FlowBehind, o.FetchFailed = e.flowBehind(ctx, board), e.fetchFailure(ctx)
	return o
}

// shortID is the fewest runes of a card id that status shows.
const shortID = 8

// shortIDs is, for each of ids, which are sorted and distinct, its shortest prefix of at
// least shortID runes that no other one starts with; an id is never cut past its end.
func shortIDs(ids []string) []string {
	// shared is how many leading runes a and b have in common.
	shared := func(a, b []rune) int {
		n := 0
		for n < len(a) && n < len(b) && a[n] == b[n] {
			n++
		}
		return n
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		r, n := []rune(id), shortID
		// In sorted order the longest prefix an id shares is with a neighbour.
		if i > 0 {
			n = max(n, shared(r, []rune(ids[i-1]))+1)
		}
		if i+1 < len(ids) {
			n = max(n, shared(r, []rune(ids[i+1]))+1)
		}
		out[i] = string(r[:min(n, len(r))])
	}
	return out
}

// markReserver sets ShortOfRoom on every card of views, which are in id order, that
// waits for room here, and ReservedSince on the oldest of them that has waited
// reserve_after. A card of weight 0 never waits for room, whatever waiting-since a
// weighted step left it.
func (e *Engine) markReserver(views []View) {
	after, now := e.d.Config.ReserveAfter, e.d.Clock.Now()
	reserved := false
	for i, v := range views {
		if v.Card.Status != state.Idle || v.Hold != nil || e.weight(v.Card.Step) == 0 {
			continue
		}
		since, ok := waitingSince(runsDir(e.d.Root), v.Card.ID)
		if !ok {
			continue
		}
		views[i].ShortOfRoom = true
		if !reserved && reserves(since, now, after) {
			began := since.Add(*after)
			views[i].ReservedSince, reserved = &began, true
		}
	}
}

// loaded is nil when the board loaded, else why it did not. A command that needs the
// board's steps, repositories or jobs returns it before it reads or writes anything.
func (e *Engine) loaded() error {
	if e.d.BoardErr != nil {
		return fmt.Errorf("board does not load: %w", e.d.BoardErr)
	}
	return nil
}

// weight is the units a card of step takes. An unloaded board has no steps, so every
// step weighs the engine default.
func (e *Engine) weight(step string) int {
	return e.d.Board.Limits(step).Units()
}

// wip is the units this checkout holds. A Config built in code has WIP 0, which reads
// as config.Load's default 1.
func (e *Engine) wip() int {
	c := max(e.d.Config.WIP, 1)
	if e.d.MaxWIP > 0 {
		c = min(c, e.d.MaxWIP)
	}
	if m := e.machineWIP(); m > 0 {
		c = min(c, m)
	}
	return c
}

// machineWIP is the machine's capacity, 0 when there is no machine limit.
func (e *Engine) machineWIP() int {
	if e.d.Machine == nil {
		return 0
	}
	return max(e.d.Machine.WIP, 1)
}

// Card folds one card; ref is its id or a unique prefix of it.
func (e *Engine) Card(ctx context.Context, ref string) (View, error) {
	_, h, board, err := e.log().LoadCard(ctx, ref)
	if err != nil {
		return View{}, err
	}
	env, err := e.holdEnv(ctx, board)
	if err != nil {
		return View{}, err
	}
	v := e.view(state.Fold(h), env)
	v.Records, v.Skipped = h.Records, h.Skipped
	return v, nil
}

// holdEnv is what HoldFor reads about this checkout.
func (e *Engine) holdEnv(ctx context.Context, board eventlog.History) (Env, error) {
	f, err := e.flowFacts(ctx, board)
	return Env{Checkout: e.d.Actor.Checkout, Flow: f}, err
}

// change writes the one event build makes from the folded card, under the lock; a
// build that returns no event (ID "") writes nothing. When the event took this
// checkout's active run away, it then signals that run; either way it stops the check
// jobs the card no longer waits on.
func (e *Engine) change(ctx context.Context, ref string, build func(*eventlog.Log, state.Card) (event.Event, error)) (state.Card, error) {
	unlock, err := e.commandLock(ctx)
	if err != nil {
		return state.Card{}, err
	}
	defer unlock()
	l := e.writer(ctx)
	id, err := e.log().Resolve(ctx, ref)
	if err != nil {
		return state.Card{}, err
	}
	c, err := e.fold(ctx, l, id)
	if err != nil {
		return state.Card{}, err
	}
	if c.NewerEvent != "" {
		return state.Card{}, fmt.Errorf("card %s: %s", c.ID, state.NewerMessage)
	}
	if c.Status == state.Cancelled {
		return state.Card{}, fmt.Errorf("card %s is cancelled", c.ID)
	}
	ev, err := build(l, c)
	switch {
	case err != nil:
		return state.Card{}, err
	case ev.ID == "":
		return c, nil
	}
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, err
	}
	after, err := e.fold(ctx, l, id)
	if err != nil {
		return state.Card{}, err
	}
	e.at("before signal")
	if r := c.Active; r != nil && r.Checkout == e.d.Actor.Checkout && (after.Active == nil || after.Active.ID != r.ID) {
		if err := e.d.Signaler.Signal(c.ID, *r); err != nil {
			return after, fmt.Errorf("%s is recorded, but signalling run %s failed (the next tick retries): %w", ev.Kind, r.ID, err)
		}
	}
	if err := e.dropStaleJobs(after); err != nil {
		return after, fmt.Errorf("%s is recorded, but stopping its check jobs failed (the next tick retries): %w", ev.Kind, err)
	}
	return after, nil
}

// dropStaleJobs stops and removes the check jobs in this checkout that c no longer
// waits on, as Decide's row 0 does.
func (e *Engine) dropStaleJobs(c state.Card) error {
	runs := runsDir(e.d.Root)
	jobs, err := readJobs(cardJobs(runs, c.ID))
	if err != nil {
		return err
	}
	mono, err := proc.Now()
	if err != nil {
		return err
	}
	for _, d := range staleJobs(c, Facts{Now: e.d.Clock.Now(), Mono: mono, Jobs: jobs}) {
		if err := dropJob(jobDir(runs, c.ID, d.Job), d.Proc); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) fold(ctx context.Context, l *eventlog.Log, card string) (state.Card, error) {
	h, err := l.Load(ctx, card)
	if err != nil {
		return state.Card{}, err
	}
	return state.Fold(h), nil
}

func (e *Engine) log() *eventlog.Log {
	return &eventlog.Log{Pages: e.d.Pages, IDs: e.d.IDs, Clock: e.d.Clock, Actor: e.d.Actor, Engine: Version, Memo: e.d.Memo, Closed: e.d.Closed}
}

// writer is the log commands write with. Its envelope flow is this checkout's tree;
// a checkout git cannot read is unversioned.
func (e *Engine) writer(ctx context.Context) *eventlog.Log {
	local, _ := e.d.Repo.Local(ctx)
	return e.writerOn(local)
}

func (e *Engine) writerOn(local flow.Local) *eventlog.Log {
	l := e.log()
	l.Flow = cmp.Or(local.Tree, "unversioned")
	return l
}

func (e *Engine) lock(ctx context.Context, wait time.Duration) (func(), error) {
	if e.noLock {
		return func() {}, nil
	}
	return lock(ctx, projectLock, filepath.Join(runsDir(e.d.Root), ".lock"), wait)
}

// commandLock is the project lock as a command that writes takes it: it waits for it, and
// calls Deps.Released once it is free. A tick does not take it this way, or a watch would
// wake itself forever.
func (e *Engine) commandLock(ctx context.Context) (func(), error) {
	unlock, err := e.lock(ctx, e.d.LockWait)
	if err != nil {
		return nil, err
	}
	return func() {
		unlock()
		if e.d.Released != nil {
			e.d.Released()
		}
	}, nil
}

func (e *Engine) at(point string) {
	if e.hook != nil {
		e.hook(point)
	}
}

func runsDir(root string) string { return filepath.Join(root, ".berimbau", "runs") }

func activeRun(c state.Card) *string {
	if c.Active == nil {
		return nil
	}
	return &c.Active.ID
}

func reasonText(reason string) map[string]string {
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil
	}
	return map[string]string{"reason": reason}
}

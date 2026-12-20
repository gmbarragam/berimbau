package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// TickResult is what one tick did.
type TickResult struct {
	Busy   bool       // another tick or a command held the project lock, so this one did nothing
	Cards  []CardTick // the cards tick took, acted on, warned about or failed on, by id
	Config string     // the config.toml this tick ran with, for the auto-take notice
	// Warnings are about the tick as a whole, not one card.
	Warnings []string
}

// CardTick is what one tick did to one card. Err stopped the card's turn; the other
// cards went on. Hold is what ended the turn, when a hold did.
type CardTick struct {
	Card     string
	Acts     []string
	Warnings []string
	Hold     *Hold
	AutoTook *AutoTake // taken this turn, before its acts
	CutShort bool      // the turn stopped at MaxActs with work left, which the next tick does
	Err      error
}

func (ct *CardTick) warn(format string, args ...any) {
	ct.Warnings = append(ct.Warnings, fmt.Sprintf(format, args...))
}

// MaxActs bounds one card's turn in one tick.
const MaxActs = 16

// Tick advances every card as far as it goes without waiting for an agent, in three
// passes: every card settles what ended and uses the slot it holds,
// then free room goes to the waiting cards and, under auto_take, to the free ones, then
// 75s are asked again. It does not wait for the project lock: when another tick or a command holds
// it, Tick returns Busy. The locks are also dropped while a workspace hook runs, so a
// command or another board answers meanwhile; a tick that cannot take them back ends
// Busy. A store that is unavailable stops the tick with
// store.ErrUnavailable; any other failure stops only its card.
func (e *Engine) Tick(ctx context.Context) (TickResult, error) {
	if err := e.loaded(); err != nil {
		return TickResult{}, err
	}
	if m := e.d.Machine; m != nil && m.Err != nil {
		// Unknown capacity is never more room: nothing is locked, written or launched.
		return TickResult{}, fmt.Errorf("%w", m.Err)
	}
	// Lock order is always the project lock, then the machine lock. The tick drops both
	// while it waits for a check (see waitCheck) and while a workspace hook runs (see
	// hookUnlocked).
	locks, err := e.acquire(ctx)
	if errors.Is(err, errLockHeld) {
		return TickResult{Busy: true}, nil
	}
	if err != nil {
		return TickResult{}, err
	}
	defer locks.release()
	t := &ticker{e: e, locks: locks, held: map[string]time.Duration{}, began: time.Now(), slots: map[string]slot{}, launched: map[string]map[JobID]bool{}, ranHere: map[string]map[string]bool{}}
	defer func() { t.finishHeld(); e.lastTick = t }()
	t.countElsewhere(ctx)
	// The one read of the whole board. A card is read again only to write for it.
	board, hs, err := foldedSnapshot(ctx, e.log(), e.d.Memo)
	if err != nil {
		return TickResult{}, err
	}
	t.runs = runsDir(e.d.Root)
	if err := t.readFlow(ctx, board); err != nil {
		return TickResult{}, err
	}
	t.see(hs)
	t.at("after snapshot")
	// A tick that lost a lock stops at once, Busy, with what it did so far.
	stopped := func(turns []CardTick) (TickResult, bool) {
		if !t.lost {
			return TickResult{}, false
		}
		res := t.result(turns)
		res.Busy = true
		return res, true
	}
	// Room may free at any card's turn, so no card without a slot takes any until every
	// card has settled. Both of the first two passes go by id. A card about to ask again
	// after an earlier tick's 75 gave its slot up, so it waits until the others had their
	// turn; of those, the one whose 75 ended first asks first.
	turns := make([]CardTick, len(hs))
	var waiting, again []int
	said := map[int]int64{} // the turn key of each of those in again, as card returns it
	for i, h := range hs {
		turns[i].Card = h.ID
		if t.card(ctx, &turns[i], settle).waits {
			waiting = append(waiting, i)
		}
		if res, ok := stopped(turns); ok {
			return res, nil
		}
		if err := turns[i].Err; errors.Is(err, store.ErrUnavailable) {
			return t.result(turns), err
		}
	}
	for _, i := range waiting {
		if end := t.card(ctx, &turns[i], giveRoom); end.yielded75 {
			again, said[i] = append(again, i), end.said75
		}
		if res, ok := stopped(turns); ok {
			return res, nil
		}
		if err := turns[i].Err; errors.Is(err, store.ErrUnavailable) {
			return t.result(turns), err
		}
	}
	slices.SortStableFunc(again, func(i, j int) int { return cmp.Compare(said[i], said[j]) })
	for _, i := range again {
		t.card(ctx, &turns[i], rerun75)
		if res, ok := stopped(turns); ok {
			return res, nil
		}
		if err := turns[i].Err; errors.Is(err, store.ErrUnavailable) {
			return t.result(turns), err
		}
	}
	return t.result(turns), nil
}

// pass is which of Tick's three passes a card's turn belongs to.
type pass int

const (
	settle   pass = iota // an idle card holding no slot starts nothing
	giveRoom             // the waiting cards ask for room
	rerun75              // the cards that stepped aside ask a 75 again
)

// result keeps the turns that have something to say.
func (t *ticker) result(turns []CardTick) TickResult {
	res := TickResult{Config: t.e.d.Config.Path, Warnings: t.warnings}
	for _, ct := range turns {
		if len(ct.Acts) > 0 || len(ct.Warnings) > 0 || ct.Hold != nil || ct.AutoTook != nil || ct.CutShort || ct.Err != nil {
			res.Cards = append(res.Cards, ct)
		}
	}
	return res
}

// ticker is one tick in progress.
type ticker struct {
	e      *Engine
	log    *eventlog.Log
	runs   string
	flow   FlowFacts                // read at the start and again after each wait, see readFlow
	waited time.Duration            // spent in WaitCheck so far
	locks  *heldLocks               // the project and machine locks, dropped while waiting for a check or running a workspace hook
	lost   bool                     // a lock was taken while the tick waited: the tick stops, Busy
	held   map[string]time.Duration // time spent per phase, see timed; tests read it
	began  time.Time                // when the tick took the project lock
	slots  map[string]slot          // by card, as last folded and observed, or as an act took it
	// seen are the folds of the last read of the whole board that are still good: of
	// the cards the tick has not written for since. Deciding to write takes a fresh one.
	seen     map[string]state.Card
	launched map[string]map[JobID]bool  // check jobs this tick started, by card
	ranHere  map[string]map[string]bool // agent runs this tick launched, by card then run id
	// reserver is the lowest card id that this tick found waiting for reserve_after or
	// longer, short of room or about to ask a 75 again, "" when none: newer cards start
	// nothing. It is not read from disk first, since the passes that give room walk by id
	// and an older card has had its turn.
	reserver string
	// elsewhere is what the other boards use, counted once under the machine lock.
	elsewhere int
	warnings  []string
}

// slot is what a card takes of this checkout's WIP: its step's weight, and how.
type slot struct {
	kind  slotKind
	units int // 0 for noSlot, and for a card of weight 0
}

type slotKind int

const (
	noSlot       slotKind = iota
	runningSlot           // runsHere
	checkingSlot          // isChecking
)

func (t *ticker) slotOf(c state.Card, jobs map[JobID]RunFacts) slot {
	switch {
	// Nothing records that a newer card's run ended, so its fold may say running for
	// ever: only its processes say what it takes.
	case c.NewerEvent != "":
		if t.liveHere(c) {
			return slot{runningSlot, t.e.weight(c.Step)}
		}
	case runsHere(c, t.e.d.Actor.Checkout):
		return slot{runningSlot, t.e.weight(c.Step)}
	case isChecking(c, jobs, t.e.usageWait(c, Env{Checkout: t.e.d.Actor.Checkout, Flow: t.flow, Paused: t.e.d.Paused})):
		return slot{checkingSlot, t.e.weight(c.Step)}
	}
	return slot{}
}

// liveHere reports whether a run or check job of c may still have a process in this
// checkout: a supervisor alive or still to start, or the agent group a dead one left.
// A read error counts, since unknown is never more room.
func (t *ticker) liveHere(c state.Card) bool {
	f, err := t.observe(c)
	if err != nil {
		return true
	}
	live := func(rf RunFacts) bool {
		switch lifeOf(rf, f) {
		case alive, starting:
			return true
		case died:
			id := rf.Proc.Agent
			if !(proc.OS{}).GroupAlive(id.PID) {
				return false
			}
			// Another process holding the pid means the group is gone and the pid reused.
			tok, _ := proc.OS{}.Token(id.PID)
			return tok == "" || tok == id.Start
		}
		return false
	}
	for _, rf := range f.Runs {
		if live(rf) {
			return true
		}
	}
	for _, rf := range f.Jobs {
		if live(rf) {
			return true
		}
	}
	return false
}

// slotOnDisk is slotOf for a card whose job directories are not read yet. A read error
// leaves an idle card without room here; its turn in tick reports it.
func (t *ticker) slotOnDisk(c state.Card) slot {
	var jobs map[JobID]RunFacts
	if c.Status == state.Idle {
		jobs, _ = readJobs(cardJobs(t.runs, c.ID))
	}
	return t.slotOf(c, jobs)
}

var errStaleClaim = errors.New("stale claim")

// turnEnd is why a card's turn stopped, where a later pass has to know. The zero value
// asks for nothing.
type turnEnd struct {
	waits     bool // settle: the card waits for room
	yielded75 bool // giveRoom: the card stepped aside before running a 75 again
	// said75 orders the yielded: when that 75 ended, in nanoseconds on this boot's
	// monotonic clock. It is 0 for a 75 of an earlier boot or with no ended_mono, which
	// ended before any of this boot's.
	said75 int64
}

// card is one card's turn in pass p: fold, observe, decide and act until Decide has
// nothing to do now. The fold is the one in seen when there is one; before anything is
// written on it, the card is read again and decided again. In settle, it also stops before an idle card holding no slot would
// start anything, or at a free card auto_take may take, and reports that the card waits
// for room. In giveRoom, it takes such a card when it fits, and stops before an idle card
// would run again a check that said 75, reporting that it yielded and that 75's turn key.
func (t *ticker) card(ctx context.Context, ct *CardTick, p pass) (end turnEnd) {
	id := ct.Card
	asked := false // auto_take asks once a turn: an ignored take is not written again
	// acts counts the writes and acts; reading a card again is not one.
	for acts := 0; acts < MaxActs; {
		c, stale := t.seen[id]
		if !stale {
			var err error
			if c, err = t.fold(ctx, id); err != nil {
				ct.Err = err
				return
			}
		}
		// Before observe, so a card the log shows running here keeps its slot if observe
		// fails, also one that started to since the tick read the slots.
		if c.NewerEvent == "" && runsHere(c, t.e.d.Actor.Checkout) {
			t.slots[id] = slot{runningSlot, t.e.weight(c.Step)}
		}
		f, err := t.observe(c)
		if err != nil {
			if errors.Is(err, contract.ErrNotRegular) && stale {
				delete(t.seen, id) // park on a fold read now
				continue
			}
			ct.Err = t.refused(ctx, c, err, ct)
			return
		}
		t.slots[id] = t.slotOf(c, f.Jobs)
		st, _ := t.e.d.Board.Step(c.Step)
		a := Decide(c, st, t.e.d.Board.Limits(c.Step), f, t.e.usageWait(c, t.env(id)))
		// A take writes a shared event, and a paused board must not claim cards.
		if h, ok := a.(Hold); ok && h.Reason == HoldNeedsTake && !asked && !t.e.d.Paused && t.e.autoTakes(c, t.flow) {
			reasons, cannot, warning := t.e.askCanRun(c, false)
			switch env := t.env(id); {
			// Another machine's card: it writes nothing, waits for no room and reserves none.
			case cannot:
				a = Hold{HoldCannotRun, reasons}
			case p == settle:
				return turnEnd{waits: true}
			// A card that does not fit keeps its hold and writes nothing: nobody took it,
			// so it neither waits nor reserves.
			case p == giveRoom && env.mayStart(t.e.weight(c.Step)):
				if stale {
					delete(t.seen, id)
					continue
				}
				asked = true
				acts++
				if warning != "" {
					ct.warn("%s", warning)
				}
				if ct.Err = t.autoTake(ctx, ct, c); ct.Err != nil {
					return
				}
				continue
			}
		}
		// Before any waiting-since is touched: until every card has settled, a card short
		// of room may be about to get it, and must not reserve.
		if p == settle && c.Status == state.Idle && t.slots[id].kind == noSlot {
			switch a.(type) {
			case NoRoom, RunCheck, Launch, PrepareWorkspace:
				return turnEnd{waits: true}
			}
		}
		switch a := a.(type) {
		case NoRoom:
			// Held by a reservation alone, the card keeps the age it has.
			if a.Short {
				ct.Err = t.wait(id)
			}
			return
		case RunCheck:
			// Decide reruns only a 75 this tick did not start.
			if ex := f.Jobs[a.Job].Exit; p == giveRoom && c.Status == state.Idle && ex != nil && ex.Class() == contract.ClassNotYet {
				// A card that has come to reserve does so before the others' turns, or
				// they take the room before it asks. A card of weight 0 asks for none, though
				// a weighted step before may have left it a waiting-since.
				if since, ok := waitingSince(t.runs, id); ok && t.e.weight(c.Step) > 0 {
					t.reserve(id, since)
				}
				end.yielded75 = true
				if ex.EndedMono.Boot == f.Mono.Boot {
					end.said75 = ex.EndedMono.Nanos
				}
				return end
			}
		}
		switch a.(type) {
		case Nothing, Yield, Hold:
		default:
			// An act writes: decide it again on a fold read now.
			if stale {
				delete(t.seen, id)
				continue
			}
		}
		// Anything else means the card is not waiting for room: it starts, parks, is
		// stopped or has lost consent.
		if err := clearWaiting(t.runs, id); err != nil {
			ct.Err = err
			return
		}
		switch a := a.(type) {
		case Nothing, Yield:
			return
		case Hold:
			ct.Hold = &a
			return
		}
		if s := describe(a); s != "" {
			ct.Acts = append(ct.Acts, s)
		}
		acts++
		err = t.act(ctx, c, a, ct)
		// After the act, not before: a check wait inside it reads every card again.
		delete(t.seen, id)
		if errors.Is(err, errLockLost) {
			return // Tick sees t.lost and stops
		}
		if errors.Is(err, errStaleClaim) {
			ct.Acts = append(ct.Acts, "the claim was stale, so nothing was launched")
			return
		}
		if err != nil {
			ct.Err = t.refused(ctx, c, err, ct)
			return
		}
	}
	ct.CutShort = true
	return
}

// refused is the outcome of a turn that failed with err. A file of a run directory
// that is not a regular file parks the card, awaiting a human, with the error (which
// names the file) as the detail, unless the card is already parked for it or cannot
// take a park (stopped, cancelled, done or failed): then it is only reported, once as
// the returned error, so nothing waits on the file. Any other error is returned as is.
func (t *ticker) refused(ctx context.Context, c state.Card, err error, ct *CardTick) error {
	if !errors.Is(err, contract.ErrNotRegular) {
		return err
	}
	switch {
	case c.Status == state.Stopped, c.Status == state.Cancelled, c.Status == state.Done, c.Status == state.Failed:
		return err
	case c.Status == state.AwaitingHuman && c.Reason == ReasonRunFileRefused:
		ct.warn("%v", err)
		return nil
	}
	d := event.ParkedData{Status: string(state.AwaitingHuman), Reason: ReasonRunFileRefused}
	ct.Acts = append(ct.Acts, "park: "+ReasonRunFileRefused)
	return t.append(ctx, t.event(c, event.Parked, nil, d, textOf("detail", err.Error())))
}

// wait records that card is short of room, and lets it reserve.
func (t *ticker) wait(card string) error {
	since, err := recordWaiting(t.runs, card, t.now())
	if err != nil {
		return err
	}
	t.reserve(card, since)
	return nil
}

// reserve makes card, waiting since then, the reserver when it has waited long enough
// and no older card reserves.
func (t *ticker) reserve(card string, since stamp.Wall) {
	if reserves(since, t.now(), t.e.d.Config.ReserveAfter) && (t.reserver == "" || card < t.reserver) {
		t.reserver = card
	}
}

func (t *ticker) fold(ctx context.Context, card string) (state.Card, error) {
	h, err := t.log.Load(ctx, card)
	if err != nil {
		return state.Card{}, err
	}
	return state.Fold(h), nil
}

// see takes the folds of hs, a read of the whole board just made, as the ones that
// are good, and counts each card's slot from them.
func (t *ticker) see(hs []foldedCard) {
	t.seen = make(map[string]state.Card, len(hs))
	for _, h := range hs {
		// The fold of a history read before is shared with that read: nothing changes
		// a fold in place.
		t.seen[h.ID] = h.Card
		t.slots[h.ID] = t.slotOnDisk(h.Card)
	}
}

// timed runs f and adds its time to phase of t.held. The phases are the slow calls that
// may run while the tick holds its locks; "other" is the rest, set when the tick ends.
func (t *ticker) timed(phase string, f func() error) error {
	start := time.Now()
	err := f()
	t.held[phase] += time.Since(start)
	return err
}

// finishHeld sets "total" (the tick's time since it took the lock), "other" (what no
// phase counts) and "longest" (the longest stretch both locks were held at once).
func (t *ticker) finishHeld() {
	total := time.Since(t.began)
	rest := total
	for _, d := range t.held {
		rest -= d
	}
	t.locks.release() // closes the last stretch; the deferred release then does nothing
	t.held["other"], t.held["total"], t.held["longest"] = max(rest, 0), total, t.locks.longest
}

// countElsewhere counts what the other boards use, under the machine lock. An error
// means no room: the whole machine is taken, and the tick says so.
func (t *ticker) countElsewhere(ctx context.Context) {
	m := t.e.d.Machine
	if m == nil || m.Elsewhere == nil {
		return
	}
	var n int
	err := t.timed("elsewhere", func() (err error) { n, err = m.Elsewhere(ctx); return })
	if err != nil {
		// Unknown is never more room: nothing launches.
		n = t.e.machineWIP()
		// A recount after a wait or a hook fails the same way: the tick says it once.
		if msg := fmt.Sprintf("could not count the other boards: %v", err); !slices.Contains(t.warnings, msg) {
			t.warnings = append(t.warnings, msg)
		}
	}
	t.elsewhere = n
}

// afterWait takes the locks again, the project lock with no wait and the machine lock
// with machineWait, and brings what the tick knows up to date with what other commands
// and boards did while it had none: the other boards' count, and every card's slot.
// When a lock is held the tick is over: lost is set.
func (t *ticker) afterWait(ctx context.Context, machineWait time.Duration) error {
	if err := t.locks.reacquire(ctx, machineWait); err != nil {
		if errors.Is(err, errLockHeld) {
			t.lost = true
			return errLockLost
		}
		return err
	}
	t.countElsewhere(ctx)
	t.seen = nil // the folds from before the wait, also when the read below fails
	board, cards, err := foldedSnapshot(ctx, t.log, t.e.d.Memo)
	if err != nil {
		return err
	}
	// A change to .berimbau/ made during the wait counts as at the start of the tick.
	if err := t.readFlow(ctx, board); err != nil {
		return err
	}
	t.see(cards)
	return nil
}

// readFlow reads the flow again: this checkout's against the board's active one, taken
// from board. The log the tick writes with carries the tree it found, so a claim records
// the flow its run uses.
func (t *ticker) readFlow(ctx context.Context, board eventlog.History) error {
	var ff FlowFacts
	err := t.timed("flowFacts", func() (err error) { ff, err = t.e.flowFacts(ctx, board); return })
	if err != nil {
		return err
	}
	t.flow, t.log = ff, t.e.writerOn(ff.Local)
	t.log.Actor = event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: t.e.d.Actor.Machine, Checkout: t.e.d.Actor.Checkout}
	return nil
}

func (t *ticker) now() time.Time { return t.e.d.Clock.Now() }

func (t *ticker) at(point string) { t.e.at(point) }

// env is the tick around card. SlotsTaken leaves the card's own units out, so its own
// check job never keeps it from collecting that job. A checking card is never
// Reserved: it is work under way, and held back it would keep its units for ever, so
// the reserver would never fit.
func (t *ticker) env(card string) Env {
	taken := 0
	for id, s := range t.slots {
		// Card ids sort by creation, so among checking cards the oldest goes first.
		if id != card && (s.kind == runningSlot || s.kind == checkingSlot && (t.slots[card].kind != checkingSlot || id < card)) {
			taken += s.units
		}
	}
	cfg := t.e.d.Config
	reserved := t.reserver != "" && card > t.reserver && t.slots[card].kind != checkingSlot
	return Env{Checkout: t.e.d.Actor.Checkout, SlotsTaken: taken, WIP: t.e.wip(), Elsewhere: t.elsewhere, MachineWIP: t.e.machineWIP(), Reserved: reserved, Launched: t.launched[card], LaunchedRuns: t.ranHere[card],
		Workspaces: t.e.d.Board.Workspace != "", InlineLeft: max(cfg.InlineWait-t.waited, 0), KillGrace: cfg.KillGrace, Flow: t.flow, Paused: t.e.d.Paused}
}

func (t *ticker) cardDir(card string) string      { return filepath.Join(t.runs, card) }
func (t *ticker) runDir(card, run string) string  { return filepath.Join(t.runs, card, run) }
func (t *ticker) jobsDir(card, key string) string { return filepath.Join(cardJobs(t.runs, card), key) }

func (t *ticker) jobDir(card string, j JobID) string { return jobDir(t.runs, card, j) }

func jobDir(runs, card string, j JobID) string {
	return filepath.Join(cardJobs(runs, card), j.Key, fmt.Sprintf("%s-%d-%d", j.Phase, j.Entry, j.Index))
}

func cardJobs(runs, card string) string { return filepath.Join(runs, card, "jobs") }

// feedbackFile holds the whole text behind a feedback event: a failing check's output
// or a reject's reason. It stays in this checkout.
func feedbackFile(runs, card, eventID string) string {
	return filepath.Join(runs, card, "feedback", eventID+".txt")
}

// observe reads this checkout's run and job directories of c. Now and Mono are taken
// first, so a file missing when read was missing at Now too.
func (t *ticker) observe(c state.Card) (Facts, error) {
	mono, err := proc.Now()
	if err != nil {
		return Facts{}, err
	}
	f := Facts{Now: t.now(), Mono: mono, Runs: map[string]RunFacts{}, Jobs: map[JobID]RunFacts{}}
	for _, r := range c.Open {
		if r.Checkout != t.e.d.Actor.Checkout {
			continue
		}
		var sup event.ProcID
		if r.Started != nil {
			sup = r.Started.Supervisor
		}
		rf, err := readRun(t.runDir(c.ID, r.ID), sup)
		if err != nil {
			return Facts{}, err
		}
		f.Runs[r.ID] = rf
	}
	if f.Strays, err = t.strays(c); err != nil {
		return Facts{}, err
	}
	jobs, err := readJobs(cardJobs(t.runs, c.ID))
	if err != nil {
		return Facts{}, err
	}
	f.Jobs = jobs
	f.RepoGone = repoGone(c, t.e.d.Board)
	f.Workspace, err = readWorkspace(t.runs, c.ID)
	switch c.Status {
	case state.Done, state.Failed, state.Cancelled:
		// An ended card keeps its record so row 2 releases once and removes it.
	default:
		f.Workspace = usableWorkspace(f.Workspace)
	}
	return f, err
}

// strays reads the run directories of c that its fold does not hold open and that have no
// exit yet. Directories that are not runs (jobs, feedback, the workspace record) have no
// spec.json and are skipped by readRun's caller below.
func (t *ticker) strays(c state.Card) (map[string]RunFacts, error) {
	entries, err := os.ReadDir(filepath.Join(t.runs, c.ID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, r := range c.Open {
		known[r.ID] = true
	}
	out := map[string]RunFacts{}
	for _, d := range entries {
		dir := t.runDir(c.ID, d.Name())
		if !d.IsDir() || known[d.Name()] || !ids.Valid(d.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, contract.ProcFile)); err != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, contract.ExitFile)); err == nil {
			continue
		}
		rf, err := readRun(dir, event.ProcID{})
		if err != nil {
			return nil, err
		}
		if rf.SupervisorAlive {
			out[d.Name()] = rf
		}
	}
	return out, nil
}

// readJobs reads every job directory under dir, a card's jobs directory.
func readJobs(dir string) (map[JobID]RunFacts, error) {
	jobs := map[JobID]RunFacts{}
	keys, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return jobs, nil
	}
	if err != nil {
		return nil, err
	}
	for _, k := range keys {
		if !k.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(dir, k.Name()))
		if err != nil {
			return nil, err
		}
		for _, d := range entries {
			id, ok := parseJob(k.Name(), d.Name())
			if !ok {
				continue
			}
			job := filepath.Join(dir, k.Name(), d.Name())
			rf, err := readRun(job, event.ProcID{})
			if err != nil {
				return nil, err
			}
			if rf.Exit != nil {
				rf.Models = checkUsage(job)
			}
			jobs[id] = rf
		}
	}
	return jobs, nil
}

// readRun reads a run or job directory: spec.json, proc.json, the supervisor's
// liveness (proc.json's, else sup), and exit.json last. A supervisor writes exit.json
// before it dies, so a dead supervisor with no exit.json really died.
func readRun(dir string, sup event.ProcID) (RunFacts, error) {
	var rf RunFacts
	s, err := contract.ReadSpec(dir)
	switch {
	case err == nil:
		rf.LaunchBy, rf.LaunchByMono = s.LaunchBy, s.LaunchByMono
	case !errors.Is(err, fs.ErrNotExist):
		return RunFacts{}, err
	}
	p, err := contract.ReadProc(dir)
	switch {
	case err == nil:
		rf.Proc, sup = &p, p.Supervisor
	case !errors.Is(err, fs.ErrNotExist):
		return RunFacts{}, err
	}
	rf.SupervisorAlive = proc.Alive(proc.OS{}, sup)
	ex, err := contract.ReadExit(dir)
	switch {
	case err == nil:
		rf.Exit = &ex
	case !errors.Is(err, fs.ErrNotExist):
		return RunFacts{}, err
	}
	return rf, nil
}

// checkUsage is what an exited check job spent: its usage.json rows, the first
// MaxModels kept, each made safe like a run's and marked RoleCheck. The check wrote
// the file before it exited, so it is whole by the time exit.json is there, and a
// tick that crashes before the event reads it again. The rows are recorded on
// check_result, or on claimed for enter and when checks that passed; a result that
// writes no event (a 75, a dropped job, the when checks behind no_agent_matched)
// leaves its spend unrecorded.
func checkUsage(job string) []event.Usage {
	rows := contract.ReadUsage(job)
	var out []event.Usage
	for _, u := range rows[:min(len(rows), event.MaxModels)] {
		u = safeUsage(u)
		u.Role = event.RoleCheck
		out = append(out, u)
	}
	return out
}

// parseJob reads a job directory name, <phase>-<entry>-<index>.
func parseJob(key, name string) (JobID, bool) {
	parts := strings.Split(name, "-")
	if len(parts) != 3 {
		return JobID{}, false
	}
	phase := CheckPhase(parts[0])
	entry, err1 := strconv.Atoi(parts[1])
	index, err2 := strconv.Atoi(parts[2])
	if phase != EnterCheck && phase != WhenCheck && phase != ExitCheck || err1 != nil || err2 != nil {
		return JobID{}, false
	}
	return JobID{Key: key, Phase: phase, Entry: entry, Index: index}, true
}

// describe is the line a person reads about an act, or "" for an act that only waits.
func describe(a Action) string {
	switch a := a.(type) {
	case DropJob:
		return fmt.Sprintf("stop and remove %s check job %s/%s-%d-%d", a.Job.Phase, a.Job.Key, a.Job.Phase, a.Job.Entry, a.Job.Index)
	case CloseOrphan:
		return fmt.Sprintf("close run %s: %s", a.Run.ID, a.Outcome)
	case Adopt:
		if a.Run.ResumeOf != nil {
			return fmt.Sprintf("run %s resumed %s", a.Run.ID, *a.Run.ResumeOf)
		}
		return fmt.Sprintf("run %s started", a.Run.ID)
	case LoseLaunch:
		return fmt.Sprintf("run %s never started: interrupted", a.Run.ID)
	case Finish:
		return fmt.Sprintf("run %s ended: %s", a.Run.ID, a.Outcome)
	case Interrupt:
		return fmt.Sprintf("run %s lost its supervisor: interrupted", a.Run.ID)
	case Backstop:
		return fmt.Sprintf("stop run %s", a.Run.ID)
	case RunCheck:
		return fmt.Sprintf("start %s check %s", a.Job.Phase, a.Check.Check)
	case PrepareWorkspace:
		return "prepare the card's workspace"
	case ReleaseWorkspace:
		return "release workspace " + a.Dir
	case RecordCheck:
		return fmt.Sprintf("%s check %s: %s", a.Job.Phase, a.Result.Check, a.Result.Outcome)
	case Advance:
		return "enter step " + a.To
	case Done:
		return "done"
	case Land:
		return "landed: " + a.Result.Check
	case Park:
		return fmt.Sprintf("park: %s (%s)", a.Status, a.Reason)
	case Launch:
		if a.ResumeOf != nil {
			return fmt.Sprintf("resume run %s with %s (attempt %d)", *a.ResumeOf, a.Agent.Name, a.Attempt)
		}
		return fmt.Sprintf("launch %s (attempt %d)", a.Agent.Name, a.Attempt)
	}
	return ""
}

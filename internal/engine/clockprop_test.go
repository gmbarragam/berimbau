package engine_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	mrand "math/rand"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/page"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

var clockSeed = flag.Int64("clockseed", 0, "run TestTicksUnderASteppingWallClock with this seed only")

const (
	clockSeeds = 16 // the default run is seeds 1 to clockSeeds
	clockOps   = 30
	clockCards = 3 // on each of the two boards

	opAdvance = 100 * time.Millisecond // what the clock moves forward at each op
)

type opKind int

const (
	opTick        opKind = iota
	opStepBack           // the wall clock steps back
	opCheck75            // the running check says 75
	opFinishAgent        // one running agent exits 0
	opLoseLaunch         // a tick whose launches start no supervisor, then their window expires
	opKinds
)

var opNames = [opKinds]string{"tick", "stepBack", "check75", "finishAgent", "loseLaunch"}

type clockOp struct {
	kind     opKind
	card     int           // finishAgent: which running agent, modulo their number
	stepBack time.Duration // stepBack only
}

func (o clockOp) String() string {
	switch o.kind {
	case opStepBack:
		return fmt.Sprintf("%s %s", opNames[o.kind], o.stepBack)
	case opFinishAgent:
		return fmt.Sprintf("%s %d", opNames[o.kind], o.card)
	}
	return opNames[o.kind]
}

func stepBackOf(r *mrand.Rand) clockOp {
	return clockOp{kind: opStepBack, stepBack: time.Second + time.Duration(r.Intn(19001))*time.Millisecond}
}

// clockSequence is the whole sequence of a seed, with at least one step back.
func clockSequence(seed int64) []clockOp {
	r := mrand.New(mrand.NewSource(seed))
	ops := make([]clockOp, clockOps)
	stepped := false
	for i := range ops {
		switch n := r.Intn(20); {
		case n < 7:
			ops[i] = clockOp{kind: opTick}
		case n < 11:
			ops[i] = stepBackOf(r)
			stepped = true
		case n < 15:
			ops[i] = clockOp{kind: opCheck75}
		case n < 18:
			ops[i] = clockOp{kind: opFinishAgent, card: r.Intn(clockCards)}
		default:
			ops[i] = clockOp{kind: opLoseLaunch}
		}
	}
	if !stepped {
		ops[r.Intn(len(ops))] = stepBackOf(r)
	}
	return ops
}

func TestClockSequenceIsFixedBySeed(t *testing.T) {
	t.Parallel()
	first, second := clockSequence(1), clockSequence(1)
	if !slices.Equal(first, second) {
		t.Fatalf("seed 1 gave two sequences:\n%v\n%v", first, second)
	}
	for seed := int64(1); seed <= 1000; seed++ {
		for _, o := range clockSequence(seed) {
			if o.kind == opStepBack && (o.stepBack < time.Second || o.stepBack > 20*time.Second || o.stepBack%time.Millisecond != 0) {
				t.Fatalf("seed %d steps back %s, want whole ms in [1s, 20s]", seed, o.stepBack)
			}
		}
	}
}

func TestClockSequencesCoverEveryOp(t *testing.T) {
	t.Parallel()
	var seen [opKinds]bool
	for seed := int64(1); seed <= clockSeeds; seed++ {
		stepped := false
		for _, o := range clockSequence(seed) {
			seen[o.kind] = true
			stepped = stepped || o.kind == opStepBack
		}
		if !stepped {
			t.Errorf("seed %d never steps the clock back", seed)
		}
	}
	for k, ok := range seen {
		if !ok {
			t.Errorf("no default seed has a %s", opNames[k])
		}
	}
}

// written is a store that remembers the events in the order they were stored. A History
// is sorted by id, so it cannot show an id minted below an earlier one.
type written struct {
	store.Pages
	events []event.Event
}

func (w *written) Create(ctx context.Context, p store.NewPage) error {
	if err := w.Pages.Create(ctx, p); err != nil {
		return err
	}
	e, err := page.Decode(p.Path, p.Body)
	if err != nil {
		return err
	}
	w.events = append(w.events, e)
	return nil
}

// steppedBench is a bench whose engine and ids read clock, with none of the wrappers that
// hide a step back, and whose stored events are kept in order.
func steppedBench(t *testing.T, clock *idstest.FakeClock, boardTOML string, scripts map[string]string) (*bench, *written) {
	t.Helper()
	b := newBench(t, boardTOML, scripts)
	w := &written{Pages: b.deps.Pages}
	b.deps.Pages, b.deps.Clock, b.deps.IDs = w, clock, ids.NewGen(clock, rand.Reader)
	return b, w
}

// agentBoard has two steps of one agent each, which ends when its run is released.
const agentBoard = "[[step]]\nid = \"plan\"\nagents = [{ name = \"wait\" }]\nnext = \"build\"\n" +
	"[[step]]\nid = \"build\"\nagents = [{ name = \"wait\" }]\n"

const runAgent = `while [ ! -f "$OUT/go-$BERIMBAU_RUN_ID" ] && [ ! -f "$OUT/stop" ]; do sleep 0.02; done`

// clockWorld is two projects under one wall clock, and what a steady clock would make of
// them. The model never reads a stamp.
type clockWorld struct {
	t     *testing.T
	seed  int64
	clock *idstest.FakeClock
	done  []clockOp // the ops so far

	// The turns project: wip 1 and a check that says 75, so its cards take turns.
	turns    *bench
	turnsLog *written
	setup    int      // events of turnsLog from setup; a 75 records none
	queue    []string // cards waiting to run the check, the next first
	checking string   // the card whose check runs, "" when none

	// The agents project: runs, launches and deadlines.
	agents    *bench
	agentsLog *written
	cards     []string
	read      int               // events of agentsLog already judged
	live      map[string]string // run to card: started, its agent still running
	exited    map[string]string // run to card: the agent exited 0, no tick has read it
	expired   map[string]string // run to card: launched into nothing, window expired
	lostOnce  map[string]bool   // cards that lost a launch, which alone may park

	reported bool // failf has named the seed
}

func newClockWorld(t *testing.T, seed int64) *clockWorld {
	t.Helper()
	w := &clockWorld{t: t, seed: seed, clock: idstest.NewFakeClock(time.Now()),
		live: map[string]string{}, exited: map[string]string{}, expired: map[string]string{}, lostOnce: map[string]bool{}}
	t.Cleanup(func() { // the bench's own helpers fail without knowing the seed
		if t.Failed() && !w.reported {
			t.Logf("%s\n%s", w.replay(), w.opLog())
		}
	})

	w.turns, w.turnsLog = steppedBench(t, w.clock, slowPR, map[string]string{"agents/wait": waiting,
		"checks/slow": slowCheck + "\nexit 75"})
	w.turns.deps.Config.InlineWait = 0
	t.Cleanup(func() { os.WriteFile(filepath.Join(w.turns.out, "check"), nil, 0o644) })
	for range clockCards {
		w.clock.Advance(time.Second)
		id := w.turns.newCard("").ID
		w.turns.moveToPR(id)
		w.queue = append(w.queue, id) // a card that never asked goes first, by id
	}
	w.setup = len(w.turnsLog.events)

	w.agents, w.agentsLog = steppedBench(t, w.clock, agentBoard, map[string]string{"agents/wait": runAgent})
	t.Cleanup(func() { os.WriteFile(filepath.Join(w.agents.out, "stop"), nil, 0o644) })
	for range clockCards {
		w.clock.Advance(time.Second)
		w.cards = append(w.cards, w.agents.newCard("").ID)
	}
	return w
}

func (w *clockWorld) failf(format string, args ...any) {
	w.t.Helper()
	w.reported = true
	w.t.Fatalf("%s: %s\n%s", w.replay(), fmt.Sprintf(format, args...), w.opLog())
}

func (w *clockWorld) replay() string {
	return fmt.Sprintf("seed=%d (rerun with -clockseed=%d)", w.seed, w.seed)
}

func (w *clockWorld) opLog() string {
	log := "ops so far:"
	for i, o := range w.done {
		log += fmt.Sprintf("\n  %2d %s", i, o)
	}
	return log
}

func (w *clockWorld) apply(o clockOp) {
	w.t.Helper()
	w.done = append(w.done, o)
	w.clock.Advance(opAdvance)
	switch o.kind {
	case opTick:
		w.tick(false)
	case opStepBack:
		w.clock.Advance(-o.stepBack)
	case opCheck75:
		w.check75()
	case opFinishAgent:
		w.finishAgent(o.card)
	case opLoseLaunch:
		w.tick(true)
	}
}

// endedNow puts exit.json's ended_at on the engine's clock: the supervisor is another
// process, on the real one. ended_mono and duration_ms stay as written.
func (w *clockWorld) endedNow(dir string) {
	w.t.Helper()
	ex, err := contract.ReadExit(dir)
	if err != nil {
		w.failf("%v", err)
	}
	ex.EndedAt = stamp.Of(w.clock.Now())
	if err := contract.WriteExit(dir, ex); err != nil {
		w.failf("%v", err)
	}
}

func (w *clockWorld) check75() {
	w.t.Helper()
	if w.checking == "" {
		return
	}
	gate := filepath.Join(w.turns.out, "check")
	write(w.t, gate, "")
	w.turns.checkExited(w.checking, 1)
	if err := os.Remove(gate); err != nil {
		w.failf("%v", err)
	}
	w.turns.rewriteExit(w.checking, func(ex *contract.Exit) { ex.EndedAt = stamp.Of(w.clock.Now()) })
	w.queue, w.checking = append(w.queue, w.checking), ""
}

func (w *clockWorld) finishAgent(n int) {
	w.t.Helper()
	if len(w.live) == 0 {
		return
	}
	runs := slices.Sorted(maps.Keys(w.live))
	run := runs[n%len(runs)]
	card := w.live[run]
	write(w.t, filepath.Join(w.agents.out, "go-"+run), "")
	dir := filepath.Join(w.agents.root, ".berimbau", "runs", card, run)
	if !eventually(w.t, "the agent's exit.json", func() bool {
		_, err := os.Stat(filepath.Join(dir, contract.ExitFile))
		return err == nil
	}) {
		w.failf("run %s of card %s never left exit.json", run, card)
	}
	w.endedNow(dir)
	delete(w.live, run)
	w.exited[run] = card
}

// tick ticks both projects and checks the five assertions. With lose, the agents'
// launches start no supervisor, as when a tick dies right after writing spec.json, and
// their launch windows are then expired.
func (w *clockWorld) tick(lose bool) {
	w.t.Helper()
	// A panic would lose the seed. An id minted below an earlier one folds the card into
	// nonsense that Decide panics on, so assertion 1 speaks first.
	defer func() {
		if p := recover(); p != nil {
			w.storedInOrder("turns", w.turnsLog.events)
			w.storedInOrder("agents", w.agentsLog.events)
			w.failf("tick panicked: %v\n%s", p, debug.Stack())
		}
	}()
	turns, turnsErr := w.turns.engine().Tick(context.Background())

	supervisor := w.agents.deps.Supervisor
	if lose {
		// Not b.hook: the last point before the supervisor starts comes before
		// spec.json, and a claim without one is lost whatever any clock says.
		w.agents.deps.Supervisor = []string{"false"}
	}
	agents, agentsErr := w.agents.engine().Tick(context.Background())
	w.agents.deps.Supervisor = supervisor

	w.storedInOrder("turns", w.turnsLog.events)   // 1
	w.storedInOrder("agents", w.agentsLog.events) // 1
	w.oneRunAtATime(w.agentsLog.events)           // 2
	launched := w.judgeEvents(lose)               // 4
	if len(w.expired) > 0 {                       // 5
		w.failf("launches with an expired window were not judged lost by this tick: run to card %v", w.expired)
	}
	if turnsErr != nil || agentsErr != nil {
		w.failf("tick: %v, %v", turnsErr, agentsErr)
	}
	for _, c := range turns.Cards {
		if c.Err != nil {
			w.failf("tick failed on card %s of turns: %v (acts %v)", c.Card, c.Err, c.Acts)
		}
	}
	for _, c := range agents.Cards {
		if slices.ContainsFunc(c.Acts, func(a string) bool { return strings.HasPrefix(a, "stop run ") }) { // 4
			w.failf("a healthy run was backstopped: card %s, acts %v", c.Card, c.Acts)
		}
		lostHere := slices.Contains(slices.Collect(maps.Values(launched)), c.Card)
		if c.Err != nil && !(lose && lostHere) {
			w.failf("tick failed on card %s of agents: %v (acts %v)", c.Card, c.Err, c.Acts)
		}
	}
	if len(w.exited) > 0 {
		w.failf("the tick did not record the end of the exited runs: run to card %v", w.exited)
	}
	w.inTurn() // 3
	if lose && len(launched) > 0 {
		w.expire(launched)
	}
}

// storedInOrder is assertion 1: each card's events, as stored, have growing ids.
func (w *clockWorld) storedInOrder(project string, events []event.Event) {
	w.t.Helper()
	last := map[string]event.Event{}
	for _, e := range events {
		if p, ok := last[e.Card]; ok && e.ID <= p.ID {
			w.failf("%s card %s stored %s %s after %s %s: ids must grow", project, e.Card, e.Kind, e.ID, p.Kind, p.ID)
		}
		last[e.Card] = e
	}
}

// oneRunAtATime is assertion 2.
func (w *clockWorld) oneRunAtATime(events []event.Event) {
	w.t.Helper()
	open := map[string]string{} // card to its run with no ending event
	for _, e := range events {
		switch e.Kind {
		case event.Claimed:
			if r := open[e.Card]; r != "" {
				w.failf("card %s claimed run %s while run %s had not ended", e.Card, *e.Run, r)
			}
			open[e.Card] = *e.Run
		case event.RunEnded, event.Interrupted:
			if open[e.Card] == *e.Run {
				delete(open, e.Card)
			}
		}
	}
}

// judgeEvents is assertion 4: nothing happens to a healthy run that a steady clock would
// not do. It moves the model on by the events of this tick and returns the runs the tick
// launched into nothing.
func (w *clockWorld) judgeEvents(lose bool) (launched map[string]string) {
	w.t.Helper()
	if n := len(w.turnsLog.events); n != w.setup {
		w.failf("a 75 records nothing, yet the turns cards got %+v", w.turnsLog.events[w.setup:])
	}
	launched = map[string]string{}
	for _, e := range w.agentsLog.events[w.read:] {
		var run string
		if e.Run != nil {
			run = *e.Run
		}
		switch e.Kind {
		case event.Claimed:
			if lose {
				launched[run] = e.Card
			}
		case event.RunStarted, event.Resumed:
			if lose {
				w.failf("run %s started with no supervisor", run)
			}
			w.live[run] = e.Card
		case event.RunEnded:
			d := decoded[event.RunEndedData](w, e)
			if w.exited[run] == "" || d.Outcome != string(contract.ClassDone) {
				w.failf("run %s of card %s ended %q, exited by the test: %t", run, e.Card, d.Outcome, w.exited[run] != "")
			}
			delete(w.exited, run)
		case event.Interrupted:
			d := decoded[event.InterruptedData](w, e)
			if w.expired[run] == "" || d.Reason != "launch_lost" {
				w.failf("healthy run %s of card %s was interrupted: %s", run, e.Card, d.Reason)
			}
			delete(w.expired, run)
		case event.Parked:
			if d := decoded[event.ParkedData](w, e); d.Reason != engine.ReasonResumesExhausted || !w.lostOnce[e.Card] {
				w.failf("card %s parked: %s", e.Card, d.Reason)
			}
		}
	}
	w.read = len(w.agentsLog.events)
	return launched
}

func decoded[T any](w *clockWorld, e event.Event) (d T) {
	w.t.Helper()
	if err := json.Unmarshal(e.Data, &d); err != nil {
		w.failf("%s %s: %v", e.Kind, e.ID, err)
	}
	return d
}

// inTurn is assertion 3: with no check running, the tick starts the one of the card
// that has waited longest; with one running, it starts nothing.
func (w *clockWorld) inTurn() {
	w.t.Helper()
	want := w.checking
	if want == "" {
		want, w.queue = w.queue[0], w.queue[1:]
	}
	var running []string
	for _, card := range slices.Concat([]string{want}, w.queue) {
		jobs, err := filepath.Glob(filepath.Join(w.turns.root, ".berimbau", "runs", card, "jobs", "*", "*"))
		if err != nil {
			w.failf("%v", err)
		}
		for _, dir := range jobs {
			if _, err := os.Stat(filepath.Join(dir, contract.ExitFile)); err != nil {
				running = append(running, card)
			}
		}
	}
	if !slices.Equal(running, []string{want}) {
		w.failf("checks run for %v, want %s, the longest waiting; then %v", running, want, w.queue)
	}
	w.checking = want
}

// expire moves the launch window of each run into the past, on both clocks.
func (w *clockWorld) expire(launched map[string]string) {
	w.t.Helper()
	mono, err := proc.Now()
	if err != nil {
		w.failf("%v", err)
	}
	for run, card := range launched {
		dir := filepath.Join(w.agents.root, ".berimbau", "runs", card, run)
		spec, err := contract.ReadSpec(dir)
		if err != nil {
			w.failf("%v", err)
		}
		spec.LaunchByMono = mono.Add(-time.Minute)
		if err := contract.WriteSpec(dir, spec); err != nil {
			w.failf("%v", err)
		}
		w.expired[run], w.lostOnce[card] = card, true
	}
	// launch_by is the engine's 30 s launch window after now, and the slack 5 s.
	w.clock.Advance(35*time.Second + 500*time.Millisecond)
}

// drain lets every agent card finish or park, then checks that more ticks, after one
// more step back, change nothing.
func (w *clockWorld) drain() {
	w.t.Helper()
	settled := func() bool {
		for _, id := range w.cards {
			c := w.agents.view(id).Card
			if c.Status != state.Done && c.Status != state.AwaitingHuman || len(c.Open) > 0 {
				return false
			}
		}
		return true
	}
	for round := 0; !settled(); round++ {
		if round == 4*clockCards {
			w.failf("the agent cards never all got done or parked")
		}
		for len(w.live) > 0 {
			w.apply(clockOp{kind: opFinishAgent})
		}
		w.apply(clockOp{kind: opTick})
	}
	events := len(w.agentsLog.events)
	w.apply(clockOp{kind: opStepBack, stepBack: 20 * time.Second})
	w.apply(clockOp{kind: opTick})
	w.apply(clockOp{kind: opTick})
	if got := w.agentsLog.events[events:]; len(got) > 0 {
		w.failf("ticks over done and parked cards stored %+v", got)
	}
}

func TestTicksUnderASteppingWallClock(t *testing.T) {
	t.Parallel()
	var seeds []int64
	for seed := int64(1); seed <= clockSeeds; seed++ {
		seeds = append(seeds, seed)
	}
	if *clockSeed != 0 {
		seeds = []int64{*clockSeed}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			ops := clockSequence(seed)
			w := newClockWorld(t, seed)
			for _, o := range ops {
				w.apply(o)
			}
			w.drain()
		})
	}
}

package engine_test

import (
	"context"
	crand "crypto/rand"
	"flag"
	"fmt"
	"math/rand"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/state"
)

// TestWIPProperty drives two boards that share one machine through seeded random
// sequences of new cards (weight 0, 1 or 2), ticks of either board and runs ending, and
// checks the capacity rules after every tick against a small model.

var wipSeed = flag.Int64("wipseed", 0, "run TestWIPProperty with this seed only")

const (
	wipSeeds = 8  // the default run is seeds 1 to wipSeeds
	wipOps   = 40 // ops per sequence, before the drain
	wipTick  = time.Second
)

type wipOpKind int

const (
	opNewCard wipOpKind = iota
	opWIPTick
	opEnd
	wipOpKinds
)

var wipOpNames = [wipOpKinds]string{"newCard", "tick", "end"}

type wipOp struct {
	kind   wipOpKind
	board  int // 0 or 1
	weight int // 0 to 2, newCard only
	pick   int // end only: which running card of the board, modulo their number
}

func (o wipOp) String() string {
	switch o.kind {
	case opNewCard:
		return fmt.Sprintf("newCard board=%d weight=%d", o.board, o.weight)
	case opEnd:
		return fmt.Sprintf("end board=%d pick=%d", o.board, o.pick)
	}
	return fmt.Sprintf("%s board=%d", wipOpNames[o.kind], o.board)
}

// wipSequence is the ops of seed. Both boards get a card first, so every seed has
// something to check.
func wipSequence(seed int64) []wipOp {
	r := rand.New(rand.NewSource(seed))
	ops := make([]wipOp, wipOps)
	for i := range ops {
		o := wipOp{board: r.Intn(2)}
		switch n := r.Intn(100); {
		case n < 30:
			o.kind = opNewCard
		case n < 75:
			o.kind = opWIPTick
		default:
			o.kind = opEnd
		}
		o.weight, o.pick = r.Intn(3), r.Intn(8)
		if o.kind != opNewCard {
			o.weight = 0
		}
		if o.kind != opEnd {
			o.pick = 0
		}
		ops[i] = o
	}
	ops[0] = wipOp{kind: opNewCard, board: 0, weight: r.Intn(3)}
	ops[1] = wipOp{kind: opNewCard, board: 1, weight: r.Intn(3)}
	return ops
}

func newCards(ops []wipOp) int {
	n := 0
	for _, o := range ops {
		if o.kind == opNewCard {
			n++
		}
	}
	return n
}

// wipConfig is what a seed fixes besides the ops: the machine's wip, each board's wip
// and max_wip (which may exceed the machine's), and reserve_after in fake seconds.
type wipConfig struct {
	machine  int
	wip      [2]int
	maxWIP   [2]int // 0: none
	reserve  time.Duration
	capacity [2]int // the model's cap: min(max_wip else wip, machine wip)
}

func wipConfigOf(seed int64) wipConfig {
	r := rand.New(rand.NewSource(seed*7919 + 1))
	c := wipConfig{machine: 2 + r.Intn(3), reserve: time.Duration(2+r.Intn(4)) * time.Second}
	for i := range c.wip {
		c.wip[i] = 1 + r.Intn(4)
		if r.Intn(3) == 0 {
			c.maxWIP[i] = 1 + r.Intn(4)
		}
		c.capacity[i] = c.wip[i]
		if c.maxWIP[i] > 0 {
			c.capacity[i] = c.maxWIP[i]
		}
		c.capacity[i] = min(c.capacity[i], c.machine)
	}
	return c
}

const wipBoard = "workspace = \".berimbau/ws\"\n[defaults]\ntimeout = \"48h\"\n" +
	"[[step]]\nid = \"w0\"\nweight = 0\nagents = [{ name = \"wait\" }]\n" +
	"[[step]]\nid = \"w1\"\nweight = 1\nagents = [{ name = \"wait\" }]\n" +
	"[[step]]\nid = \"w2\"\nweight = 2\nagents = [{ name = \"wait\" }]\n"

type wipCard struct{ board, weight int }

type wipWorld struct {
	t       *testing.T
	seed    int64
	cfg     wipConfig
	benches [2]*bench
	clk     *idstest.FakeClock
	cards   map[string]wipCard
	bound   int            // reserveBound
	waited  map[string]int // reserver card -> ticks it had room and did not launch
	done    []string
}

func newWIPWorld(t *testing.T, seed int64, ops []wipOp) *wipWorld {
	t.Helper()
	w := &wipWorld{t: t, seed: seed, cfg: wipConfigOf(seed), clk: idstest.NewFakeClock(time.Now()),
		cards: map[string]wipCard{}, waited: map[string]int{}}
	// reserveBound: a reserver with room at the start of a tick launches in it, unless
	// older idle cards of its board launch first and use the room. Each such tick
	// launches at least one of them, and there are no more cards than the sequence
	// creates, so the reserver launches within that many ticks with room.
	w.bound = newCards(ops)
	lock := filepath.Join(t.TempDir(), "launch.lock")
	for i := range w.benches {
		b := newBench(t, wipBoard, map[string]string{"agents/wait": oneByOne, "ws": "FAIL=\n" + wsHook})
		release(t, b)
		after := w.cfg.reserve
		b.deps.Clock, b.deps.IDs = w.clk, &inOrder{gen: ids.NewGen(w.clk, crand.Reader)}
		b.deps.Config.WIP, b.deps.Config.ReserveAfter = w.cfg.wip[i], &after
		b.deps.MaxWIP = w.cfg.maxWIP[i]
		w.benches[i] = b
	}
	for i, b := range w.benches {
		other := w.benches[1-i]
		b.deps.Machine = &engine.Machine{WIP: w.cfg.machine, LockPath: lock,
			Elsewhere: func(ctx context.Context) (int, error) {
				o, err := engine.Open(other.deps).Overview(ctx, false)
				return o.Used, err
			}}
	}
	return w
}

func (w *wipWorld) failf(format string, args ...any) {
	w.t.Helper()
	log := "ops so far:"
	for i, o := range w.done {
		log += fmt.Sprintf("\n  %2d %s", i, o)
	}
	w.t.Fatalf("seed=%d (rerun with -wipseed=%d): %s\nconfig: %+v\n%s", w.seed, w.seed, fmt.Sprintf(format, args...), w.cfg, log)
}

// snap is a board as Overview shows it, with the model's reading of it.
type wipSnap struct {
	o      engine.Overview
	status map[string]state.Status
	ids    []string // in id order
	used   int      // the weights of the running cards, read from the views
	resv   string   // the reserver, "" if none
}

func (w *wipWorld) snap(i int) wipSnap {
	w.t.Helper()
	o, err := w.benches[i].engine().Overview(ctx, false)
	if err != nil {
		w.t.Fatal(err)
	}
	s := wipSnap{o: o, status: map[string]state.Status{}}
	for _, v := range o.Cards {
		id := v.Card.ID
		s.status[id] = v.Card.Status
		s.ids = append(s.ids, id)
		if v.Card.Status == state.Running {
			s.used += w.cards[id].weight
		}
		if v.ReservedSince != nil {
			s.resv = id
		}
	}
	return s
}

func (w *wipWorld) apply(o wipOp) {
	w.t.Helper()
	w.done = append(w.done, o.String())
	b := w.benches[o.board]
	switch o.kind {
	case opNewCard:
		id := b.cardIn(fmt.Sprintf("w%d", o.weight))
		w.cards[id] = wipCard{o.board, o.weight}
	case opEnd:
		s := w.snap(o.board)
		var running []string
		for _, id := range s.ids {
			if s.status[id] == state.Running {
				running = append(running, id)
			}
		}
		if len(running) == 0 {
			return
		}
		write(w.t, filepath.Join(b.out, "go-"+running[o.pick%len(running)]), "")
		time.Sleep(30 * time.Millisecond) // the agent polls at 0.02 s
	case opWIPTick:
		w.clk.Advance(wipTick)
		w.tick(o.board, true)
	}
}

// tick is one tick of board i and the checks after it. With again it ticks once more
// when a card with room is still idle, and checks that the card then runs.
func (w *wipWorld) tick(i int, again bool) {
	w.t.Helper()
	pre := [2]wipSnap{w.snap(0), w.snap(1)}
	room := w.room(pre, i)
	b := w.benches[i]
	b.tick()
	post := [2]wipSnap{w.snap(0), w.snap(1)}
	w.check(i, pre, post, room)
	if !again {
		return
	}
	stuck := w.stuck(post, i)
	if len(stuck) == 0 {
		return
	}
	w.done = append(w.done, fmt.Sprintf("tick board=%d (again: %v have room and are idle)", i, stuck))
	w.tick(i, false)
	after := w.snap(i)
	for _, id := range stuck {
		if after.status[id] == state.Idle {
			w.failf("card %s (weight %d, board %d) is still idle after two ticks with room free", id, w.cards[id].weight, i)
		}
	}
}

// room is the free units of board i: its cap less its own use, and the machine's less
// both boards'.
func (w *wipWorld) room(s [2]wipSnap, i int) int {
	return min(w.cfg.capacity[i]-s[i].used, w.cfg.machine-s[0].used-s[1].used)
}

// stuck is the idle cards of board i that fit the free room and that no older
// reserver holds back, and every idle card of weight 0, whatever the room.
func (w *wipWorld) stuck(s [2]wipSnap, i int) []string {
	var out []string
	room := w.room(s, i)
	for _, v := range s[i].o.Cards {
		id := v.Card.ID
		wt := w.cards[id].weight
		if v.Card.Status != state.Idle || v.Hold != nil || wt > 0 && (wt > w.cfg.capacity[i] || wt > room) {
			continue
		}
		if r := s[i].resv; wt > 0 && r != "" && r < id {
			continue
		}
		out = append(out, id)
	}
	return out
}

func (w *wipWorld) check(i int, pre, post [2]wipSnap, room int) {
	w.t.Helper()
	for j := range post {
		c := w.cfg.capacity[j]
		if post[j].used > c {
			w.failf("board %d uses %d units, its cap is %d", j, post[j].used, c)
		}
		if post[j].o.Used != post[j].used {
			w.failf("board %d: overview counts %d units used, the running cards weigh %d", j, post[j].o.Used, post[j].used)
		}
		if post[j].o.WIP != c {
			w.failf("board %d: overview wip %d, want min(max_wip else wip, machine) = %d", j, post[j].o.WIP, c)
		}
	}
	if n := post[0].used + post[1].used; n > w.cfg.machine {
		w.failf("%d units in use across both boards, the machine holds %d", n, w.cfg.machine)
	}
	// A card heavier than the cap parks too_heavy at its first tick; it never waits.
	for _, id := range post[i].ids {
		if w.cards[id].weight > w.cfg.capacity[i] && post[i].status[id] == state.Idle {
			w.failf("card %s weighs %d, above the cap %d of board %d, and is idle: it must park", id, w.cards[id].weight, w.cfg.capacity[i], i)
		}
	}
	// A reserver holds newer cards back, and launches once it has room.
	r := pre[i].resv
	if r == "" {
		return
	}
	if post[i].status[r] == state.Idle {
		for _, id := range post[i].ids {
			if id > r && w.cards[id].weight > 0 && pre[i].status[id] == state.Idle && post[i].status[id] == state.Running {
				w.failf("card %s launched past the reserver %s of board %d", id, r, i)
			}
		}
		if room >= w.cards[r].weight {
			w.waited[r]++
			if w.waited[r] > w.bound {
				w.failf("reserver %s had room in %d ticks and did not launch (bound %d)", r, w.waited[r], w.bound)
			}
		}
	}
}

// drain ends every run and ticks until every card is done or parked.
func (w *wipWorld) drain() {
	w.t.Helper()
	for round := 0; round < 4*len(w.cards); round++ {
		if w.quiet() {
			return
		}
		for _, b := range w.benches {
			write(w.t, filepath.Join(b.out, "go"), "")
		}
		w.done = append(w.done, "drain round")
		for i := range w.benches {
			w.clk.Advance(wipTick)
			w.tick(i, true)
		}
		time.Sleep(30 * time.Millisecond) // released agents poll at 0.02 s; a round may end none
	}
	if !w.quiet() {
		w.failf("cards still not done or parked after %d drain rounds", 4*len(w.cards))
	}
}

func (w *wipWorld) quiet() bool {
	for i, b := range w.benches {
		for _, id := range w.snap(i).ids {
			if !quiet(b.view(id).Card) {
				return false
			}
		}
	}
	return true
}

func wipSeedList() []int64 {
	if *wipSeed != 0 {
		return []int64{*wipSeed}
	}
	var seeds []int64
	for s := int64(1); s <= wipSeeds; s++ {
		seeds = append(seeds, s)
	}
	return seeds
}

func TestWIPProperty(t *testing.T) {
	t.Parallel()
	for _, seed := range wipSeedList() {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			ops := wipSequence(seed)
			w := newWIPWorld(t, seed, ops)
			for _, o := range ops {
				w.apply(o)
			}
			w.drain()
		})
	}
}

func TestWIPSequenceIsFixedBySeed(t *testing.T) {
	t.Parallel()
	if a, b := wipSequence(1), wipSequence(1); !reflect.DeepEqual(a, b) {
		t.Fatalf("seed 1 gave two sequences:\n%v\n%v", a, b)
	}
	if reflect.DeepEqual(wipSequence(1), wipSequence(2)) {
		t.Fatal("seeds 1 and 2 gave the same sequence")
	}
}

func TestWIPSequencesCoverEveryOp(t *testing.T) {
	t.Parallel()
	kinds, boards, weights := map[wipOpKind]bool{}, map[int]bool{}, map[int]bool{}
	tickedAfterCard := map[int]bool{}
	for seed := int64(1); seed <= wipSeeds; seed++ {
		have := map[int]bool{}
		for _, o := range wipSequence(seed) {
			kinds[o.kind], boards[o.board] = true, true
			switch o.kind {
			case opNewCard:
				weights[o.weight], have[o.board] = true, true
			case opWIPTick:
				if have[o.board] {
					tickedAfterCard[o.board] = true
				}
			}
		}
	}
	var missing []string
	for k := wipOpKind(0); k < wipOpKinds; k++ {
		if !kinds[k] {
			missing = append(missing, wipOpNames[k])
		}
	}
	for _, n := range []int{0, 1} {
		if !boards[n] || !tickedAfterCard[n] {
			missing = append(missing, fmt.Sprintf("board %d (seen %v, ticked after a card %v)", n, boards[n], tickedAfterCard[n]))
		}
	}
	for _, n := range []int{0, 1, 2} {
		if !weights[n] {
			missing = append(missing, fmt.Sprintf("weight %d", n))
		}
	}
	if len(missing) > 0 {
		t.Fatalf("the default seeds never have: %s", strings.Join(missing, ", "))
	}
	// the generated configs reach the edges: a board above the machine, max_wip under wip
	var above, maxBelow, capOne, machine2 bool
	for seed := int64(1); seed <= wipSeeds; seed++ {
		c := wipConfigOf(seed)
		machine2 = machine2 || c.machine == 2
		for i := range c.wip {
			above = above || c.wip[i] > c.machine
			maxBelow = maxBelow || (c.maxWIP[i] > 0 && c.maxWIP[i] < c.wip[i])
			capOne = capOne || c.capacity[i] == 1
		}
	}
	if !above || !maxBelow || !capOne || !machine2 {
		t.Fatalf("configs miss an edge: board above machine %v, max_wip under wip %v, cap 1 %v, machine 2 %v", above, maxBelow, capOne, machine2)
	}
}

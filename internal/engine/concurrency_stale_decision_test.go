package engine_test

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/state"
)

// beforeMint runs f once, the first time New is called after armed is set: another
// process's write that lands between this tick's fold and its next event.
type beforeMint struct {
	gen   ids.IDGen
	armed atomic.Bool
	f     func()
}

func (g *beforeMint) New(after string) string {
	if g.armed.CompareAndSwap(true, false) {
		g.f()
	}
	return g.gen.New(after)
}

// A person in checkout B stops the card while checkout A's tick, which read the card
// before the stop, advances it: the stale step_entered does not undo the stop.
func TestStaleStepEnteredDoesNotUndoAStop(t *testing.T) {
	b := newBench(t, `
[[step]]
id = "build"
agents = [{ name = "builder" }]
exit = [{ check = "review" }]
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "shipper" }]
`, map[string]string{
		"agents/builder": `echo build >> "$OUT/ran"`,
		"agents/shipper": `echo ship >> "$OUT/ran"`,
		"checks/review":  `exit 0`,
	})
	c := b.newCard("")
	other := b.checkout()
	other.IDs = &inOrder{gen: ids.New()}
	person := engine.Open(other)

	da := b.deps
	g := &beforeMint{gen: &inOrder{gen: ids.New()}}
	da.IDs = g
	var stopErr error
	g.f = func() {
		if !noStop {
			_, stopErr = person.Stop(ctx, c.ID, "hold on")
		}
	}
	a := engine.Open(da)
	engine.SetHook(a, func(p string) {
		if p == "after check_result" {
			g.armed.Store(true)
		}
	})
	for range 200 {
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		v := b.view(c.ID)
		if v.Card.Step == "ship" || v.Card.Status == state.Stopped && len(v.Card.Open) == 0 {
			break
		}
		if strings.Contains(b.read("ran"), "ship") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if stopErr != nil {
		t.Fatalf("stop: %v", stopErr)
	}
	// One more tick so A acts on what the fold now says.
	for range 20 {
		a.Tick(ctx)
		time.Sleep(30 * time.Millisecond)
	}
	v := b.view(c.ID)
	var log []string
	for _, r := range v.Records {
		log = append(log, string(r.Kind)+"("+r.Step+")")
	}
	t.Logf("events: %s", strings.Join(log, " "))
	t.Logf("warnings: %v", v.Card.Warnings)
	t.Logf("agents that ran: %q", b.read("ran"))
	t.Logf("card: status=%s step=%s", v.Card.Status, v.Card.Step)
	var stopAccepted bool
	for _, r := range v.Records {
		if r.Kind == event.Stopped {
			stopAccepted = true
		}
	}
	if stopAccepted && v.Card.Status != state.Stopped {
		t.Errorf("the person's stop was accepted, yet the card is %s in step %s", v.Card.Status, v.Card.Step)
	}
}

var noStop = os.Getenv("PROBE_NOSTOP") != ""

// Two checkouts of one person, auto_take on, own id generators (two processes), tick
// concurrently over fresh cards: each card's agent runs once.
func TestTwoCheckoutsAutoTakeRaceRunsEachCardOnce(t *testing.T) {
	b := autoBench(t, soloStep)
	b.deps.IDs = &inOrder{gen: ids.New()}
	other := b.checkout()
	other.IDs = &inOrder{gen: ids.New()}
	engines := []*engine.Engine{engine.Open(b.deps), engine.Open(other)}
	var cards []string
	for range 4 {
		cards = append(cards, b.cardBy(b.deps))
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, e := range engines {
		wg.Go(func() {
			<-start
			for end := time.Now().Add(25 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
				res, err := e.Tick(ctx)
				if err != nil {
					t.Errorf("tick: %v", err)
					return
				}
				for _, c := range res.Cards {
					if c.Err != nil {
						t.Errorf("card %s: %v", c.Card, c.Err)
					}
				}
				all := true
				for _, id := range cards {
					if v, err := e.Card(ctx, id); err != nil || !quiet(v.Card) {
						all = false
					}
				}
				if all {
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
	for _, id := range cards {
		v := b.view(id)
		t.Logf("%s: %s %v warnings=%v", id, v.Card.Status, kinds(v), v.Card.Warnings)
	}
	inv := strings.Fields(b.read("invocations"))
	t.Logf("invocations: %d for %d cards", len(inv), len(cards))
	if len(inv) != len(cards) {
		t.Errorf("agent ran %d times for %d cards", len(inv), len(cards))
	}
}

// The person takes the card in checkout B while checkout A's tick, which read it as
// taken in A, is about to claim its run: A's claim yields and B runs the card to done.
func TestTakeInAnotherCheckoutBeforeAClaimStillRunsTheCard(t *testing.T) {
	b := newBench(t, `
[[step]]
id = "build"
agents = [{ name = "builder" }]
exit = [{ check = "review" }]
`, map[string]string{
		"agents/builder": `echo build >> "$OUT/ran"`,
		"checks/review":  `echo review >> "$OUT/ran"; exit 0`,
	})
	c := b.newCard("") // taken in A
	other := b.checkout()
	other.IDs = &inOrder{gen: ids.New()}
	person := engine.Open(other)
	da := b.deps
	g := &beforeMint{gen: &inOrder{gen: ids.New()}}
	da.IDs = g
	var takeErr error
	g.f = func() { _, takeErr = person.Take(ctx, c.ID) }
	a := engine.Open(da)
	engine.SetHook(a, func(p string) {
		if p == "after snapshot" {
			g.armed.Store(true)
		}
	})
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	engine.SetHook(a, func(string) {})
	if takeErr != nil {
		t.Fatalf("take: %v", takeErr)
	}
	for range 100 {
		a.Tick(ctx)
		person.Tick(ctx)
		time.Sleep(50 * time.Millisecond)
	}
	v := b.view(c.ID)
	var log []string
	for _, r := range v.Records {
		log = append(log, string(r.Kind))
	}
	t.Logf("events: %s", strings.Join(log, " "))
	t.Logf("card: status=%s phase=%s warnings=%v", v.Card.Status, v.Card.Phase, v.Card.Warnings)
	t.Logf("ran: %q", b.read("ran"))
	for _, e := range []*engine.Engine{a, person} {
		w, _ := e.Card(ctx, c.ID)
		t.Logf("seen from checkout %s: mine=%v runsHere=%v hold=%+v", engine.ActorOf(e).Checkout, w.Mine, w.RunsHere, w.Hold)
	}
	if v.Card.Status != state.Done {
		t.Errorf("after 100 ticks of both checkouts the card is %s/%s, not done", v.Card.Status, v.Card.Phase)
	}
}

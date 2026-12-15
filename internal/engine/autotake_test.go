package engine_test

import (
	"crypto/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/ids"
	"berimbau/internal/state"
	"berimbau/internal/store/filestore"
)

const soloStep = "[[step]]\nid = \"work\"\nagents = [{ name = \"once\" }]\n"

func autoBench(t *testing.T, board string) *bench {
	t.Helper()
	b := newBench(t, board, map[string]string{"agents/once": `echo "$BERIMBAU_CARD_ID" >> "$OUT/invocations"`})
	b.deps.Config.AutoTake = true
	return b
}

func (b *bench) takens(card string) []event.TakenData {
	b.t.Helper()
	return dataOf[event.TakenData](b.t, b.view(card), event.Taken)
}

func autoTook(res ...engine.TickResult) (cards []string, firsts int) {
	for _, r := range res {
		for _, c := range r.Cards {
			if c.AutoTook == nil {
				continue
			}
			cards = append(cards, c.Card)
			if c.AutoTook.First {
				firsts++
			}
		}
	}
	return cards, firsts
}

func TestAutoTakeRunsFreeCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	c := b.untaken()
	res := b.tick()
	if got, _ := autoTook(res); !slices.Equal(got, []string{c.ID}) {
		t.Fatalf("took %v: %+v", got, res)
	}
	v := b.view(c.ID)
	if d := b.takens(c.ID); len(d) != 1 || !d[0].Auto || d[0].Epoch != v.Card.Epoch {
		t.Fatalf("taken = %+v", d)
	}
	if !slices.Contains(kinds(v), event.Claimed) {
		t.Fatalf("no run was launched: %v", kinds(v))
	}
	for _, r := range v.Records {
		if r.Kind == event.Taken && (r.Actor.Kind != event.ActorHuman || r.Actor.ID != "github:ana") {
			t.Errorf("taken actor = %+v, want the person", r.Actor)
		}
	}
	if k := v.Card.Consent; k == nil || !k.Auto {
		t.Errorf("consent = %+v", k)
	}
	b.until(c.ID, "done", is(state.Done))
	if n := len(b.takens(c.ID)); n != 1 {
		t.Errorf("%d taken events, want 1", n)
	}
}

func TestAutoTakeOff(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	b.deps.Config.AutoTake = false
	c := b.untaken()
	res := b.tick()
	if len(res.Cards) != 1 || res.Cards[0].Hold == nil || res.Cards[0].Hold.Reason != engine.HoldNeedsTake {
		t.Fatalf("tick = %+v, want the needs_take hold", res)
	}
	if v := b.view(c.ID); len(v.Records) != 1 || v.AutoTakeable {
		t.Errorf("events %v, auto takeable %v", kinds(v), v.AutoTakeable)
	}
}

func TestAutoTakeSkips(t *testing.T) {
	t.Parallel()
	owned := func(owner string) string { return soloStep + "owner = \"" + owner + "\"\n" }
	for _, tc := range []struct {
		name, board string
		setup       func(b *bench, card string)
		taken       bool
	}{
		{"consented elsewhere", soloStep, func(b *bench, card string) {
			if _, err := engine.Open(b.checkout()).Take(ctx, card); err != nil {
				b.t.Fatal(err)
			}
		}, false},
		{"owned by another", owned("github:bob"), func(*bench, string) {}, false},
		{"stopped", soloStep, func(b *bench, card string) {
			if _, err := b.engine().Stop(ctx, card, ""); err != nil {
				b.t.Fatal(err)
			}
		}, false},
		{"cancelled", soloStep, func(b *bench, card string) {
			if _, err := b.engine().Cancel(ctx, card, ""); err != nil {
				b.t.Fatal(err)
			}
		}, false},
		{"at a gate", soloStep, func(b *bench, card string) { b.park(card, "awaiting_human", "gate") }, false},
		{"failed", soloStep, func(b *bench, card string) { b.park(card, "failed", "attempts_exhausted") }, false},
		{"flow dirty", soloStep, func(b *bench, _ string) { b.fake.SetDirty(true) }, false},
		{"flow outdated", soloStep, func(b *bench, _ string) { b.fake.CommitLocal(soloStep + "# newer\n") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := autoBench(t, tc.board)
			c := b.untaken()
			tc.setup(b, c.ID)
			before := len(b.view(c.ID).Records)
			res := b.tick()
			got, _ := autoTook(res)
			if tc.taken != (len(got) == 1) {
				t.Fatalf("took %v, want taken %v: %+v", got, tc.taken, res)
			}
			if !tc.taken {
				if v := b.view(c.ID); len(v.Records) != before || v.AutoTakeable {
					t.Errorf("events %v (had %d), auto takeable %v", kinds(v), before, v.AutoTakeable)
				}
			}
		})
	}
	t.Run("owned by me in other case", func(t *testing.T) {
		t.Parallel()
		b := autoBench(t, owned("github:ana"))
		c := b.untaken()
		// Every login the log records is lowercase, so only the pure rule can be asked.
		ff := engine.FlowFacts{Active: &state.FlowVersion{Tree: "t"}, Local: flow.Local{Tree: "t"}}
		for who, want := range map[string]bool{"github:Ana": true, "github:bob": false} {
			if got := engine.FreeToTake(c, ff, who, "here"); got != want {
				t.Errorf("free to take for %s = %v, want %v", who, got, want)
			}
		}
	})
	t.Run("no active flow", func(t *testing.T) {
		t.Parallel()
		b := autoBench(t, soloStep)
		d := b.deps
		d.Pages = &filestore.Store{Root: t.TempDir(), Author: "github:ana"}
		c, err := engine.Open(d).New(ctx, "a card", "")
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Open(d).Tick(ctx)
		if got, _ := autoTook(res); err != nil || len(got) != 0 {
			t.Fatalf("took %v of %s, %v", got, c.ID, err)
		}
	})
}

func TestAutoTakeOnlyWhatFits(t *testing.T) {
	t.Parallel()
	b := weighted(t, 2, 1, 3)
	b.deps.Config.AutoTake = true
	heavy := b.untaken().ID
	if _, err := b.engine().Move(ctx, heavy, "w3", ""); err != nil {
		t.Fatal(err)
	}
	one, two, three := b.untaken().ID, b.untaken().ID, b.untaken().ID
	res := b.tick()
	if got, _ := autoTook(res); !slices.Equal(got, []string{one, two}) {
		t.Fatalf("took %v, want %v", got, []string{one, two})
	}
	b.want("idle running running idle", heavy, one, two, three)
	if n := len(b.takens(three)); n != 0 || b.waitingSince(three) != "" {
		t.Fatalf("the third card has %d takes and waiting-since %q", n, b.waitingSince(three))
	}
	write(t, b.out+"/go", "")
	b.until(three, "done", is(state.Done))
	v := b.view(heavy)
	if v.Card.Status != state.Idle || len(v.Records) != 2 || v.AutoTakeable || b.waitingSince(heavy) != "" {
		t.Errorf("the heavy card is %s with %v, auto takeable %v", v.Card.Status, kinds(v), v.AutoTakeable)
	}
}

func TestAutoTakeRespectsReservation(t *testing.T) {
	t.Parallel()
	b, clk := reserving(t, wait(10*time.Minute))
	first := b.cardIn("w1")
	b.tick()
	heavy := b.cardIn("w3")
	b.tick()
	clk.Advance(11 * time.Minute)
	b.deps.Config.AutoTake = true
	free := b.untaken().ID
	b.tick()
	if n := len(b.takens(free)); n != 0 {
		t.Fatalf("a card behind the reservation of %s was taken %d times", heavy, n)
	}
	b.want("running idle idle", first, heavy, free)
}

func TestAutoTakeOlderWaitingCardFirst(t *testing.T) {
	t.Parallel()
	b := newBench(t, soloStep, map[string]string{"agents/once": oneByOne})
	release(t, b)
	running, waits := b.newCard("").ID, b.newCard("").ID
	b.tick()
	b.deps.Config.AutoTake = true
	free := b.untaken().ID
	write(t, b.out+"/go-"+running, "")
	b.until(running, "done", is(state.Done))
	b.want("running idle", waits, free)
	if n := len(b.takens(free)); n != 0 {
		t.Fatalf("the free card was taken %d times", n)
	}
}

func TestAutoTakeStepConsent(t *testing.T) {
	t.Parallel()
	step := func(id, next string, weight string) string {
		return "[[step]]\nid = \"" + id + "\"\nweight = " + weight + "\nagents = [{ name = \"once\" }]\n" + next
	}
	b := autoBench(t, step("a", "next = \"b\"\n", "1")+step("b", "next = \"c\"\n", "2")+step("c", "", "3"))
	b.deps.Config.Consent, b.deps.Config.WIP = "step", 2
	c := b.untaken().ID
	b.until(c, "idle in step c", func(c state.Card) bool { return c.Step == "c" })
	b.tick()
	d := b.takens(c)
	if len(d) != 2 || d[0].Epoch == d[1].Epoch || d[1].Scope != "step" {
		t.Fatalf("taken = %+v, want one per visit that fits", d)
	}
	if h := b.hold(c); h == nil || h.Reason != engine.HoldNeedsTake {
		t.Errorf("hold in step c = %+v", h)
	}
}

func TestAutoTakeFirstNoticeOnce(t *testing.T) {
	t.Parallel()
	b := weighted(t, 2, 1)
	b.deps.Config.AutoTake = true
	b.untaken()
	b.untaken()
	first := b.tick()
	third := b.untaken().ID
	write(t, b.out+"/go", "")
	res := []engine.TickResult{first}
	for end := time.Now().Add(20 * time.Second); len(b.takens(third)) == 0; {
		if time.Now().After(end) {
			t.Fatalf("card %s was never taken", third)
		}
		res = append(res, b.tick())
		time.Sleep(20 * time.Millisecond)
	}
	got, firsts := autoTook(res...)
	if len(got) != 3 || firsts != 1 {
		t.Fatalf("took %v with First %d times, want 3 and once", got, firsts)
	}
	b.allDone(got...)
}

func TestAutoTakeCrashAfterTaken(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	c := b.untaken().ID
	e := b.engine()
	engine.SetHook(e, func(point string) {
		if point == "after auto take" {
			panic("crash")
		}
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("the tick did not reach the crash point")
			}
		}()
		e.Tick(ctx)
	}()
	b.until(c, "done", is(state.Done))
	if n := len(b.takens(c)); n != 1 {
		t.Errorf("%d taken events, want 1", n)
	}
}

// bobsCheckout is a second checkout of b's project, run by github:bob.
func (b *bench) bobsCheckout() engine.Deps {
	b.t.Helper()
	d := b.as("github:bob", b.checkout())
	if got := engine.ActorOf(engine.Open(d)).ID; got != "github:bob" || b.deps.Config.Identity != "github:ana" {
		b.t.Fatalf("the second person is %s and the first %s", got, b.deps.Config.Identity)
	}
	b.activate(d)
	return d
}

// cardBy is `add --no-take` in the checkout d.
func (b *bench) cardBy(d engine.Deps) string {
	b.t.Helper()
	c, err := engine.Open(d).New(ctx, "a card", "")
	if err != nil {
		b.t.Fatal(err)
	}
	return c.ID
}

func (b *bench) tickIn(d engine.Deps) engine.TickResult {
	b.t.Helper()
	res, err := engine.Open(d).Tick(ctx)
	if err != nil || slices.ContainsFunc(res.Cards, func(c engine.CardTick) bool { return c.Err != nil }) {
		b.t.Fatalf("tick: %+v, %v", res, err)
	}
	return res
}

func TestAutoTakeOnlyMine(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	bob := b.bobsCheckout()
	anas, bobs := b.cardBy(b.deps), b.cardBy(bob)
	for _, who := range []struct {
		d    engine.Deps
		mine string
	}{{b.deps, anas}, {bob, bobs}} {
		if got, _ := autoTook(b.tickIn(who.d)); !slices.Equal(got, []string{who.mine}) {
			t.Fatalf("%s took %v, want only %s", who.d.Config.Identity, got, who.mine)
		}
	}
	for _, card := range []string{anas, bobs} {
		if d := b.takens(card); len(d) != 1 || !d[0].Auto {
			t.Errorf("taken of %s = %+v, want one auto take", card, d)
		}
	}
}

func TestAutoTakeOwnerBeatsCreator(t *testing.T) {
	t.Parallel()
	owned := soloStep + "owner = \"github:ana\"\n"
	bobsStep := soloStep + "owner = \"github:bob\"\n"
	assign := func(to string, step bool) func(b *bench, by *engine.Engine, card string) {
		return func(b *bench, by *engine.Engine, card string) {
			if _, err := by.Assign(ctx, card, to, step); err != nil {
				b.t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, board string
		bobCreates  bool
		setup       []func(b *bench, by *engine.Engine, card string)
		takes       string
	}{
		{"card owner", soloStep, true, []func(*bench, *engine.Engine, string){assign("github:ana", false)}, "github:ana"},
		{"assigned", soloStep, false, []func(*bench, *engine.Engine, string){assign("github:bob", false)}, "github:bob"},
		{"step assignee", soloStep, true, []func(*bench, *engine.Engine, string){assign("github:ana", true)}, "github:ana"},
		{"step owner over creator", owned, true, nil, "github:ana"},
		{"another's step", bobsStep, false, nil, "github:bob"},
		{"assigned then none", soloStep, false, []func(*bench, *engine.Engine, string){assign("github:bob", false), assign("none", false)}, "github:ana"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := autoBench(t, tc.board)
			bob := b.bobsCheckout()
			creator := b.deps
			if tc.bobCreates {
				creator = bob
			}
			card := b.cardBy(creator)
			// An assignment is refused to all but the owner: ana's first, bob's after it.
			by := creator
			for _, set := range tc.setup {
				set(b, engine.Open(by), card)
				if v := b.view(card); v.Card.EffectiveOwner() == "github:bob" {
					by = bob
				}
			}
			// The one who must not take ticks first, so the other's take cannot hide it.
			order := []engine.Deps{bob, b.deps}
			if tc.takes == "github:bob" {
				order = []engine.Deps{b.deps, bob}
			}
			for _, d := range order {
				got, _ := autoTook(b.tickIn(d))
				if want := d.Config.Identity == tc.takes; want != (len(got) == 1) {
					t.Errorf("%s took %v, want taken %v", d.Config.Identity, got, want)
				}
			}
		})
	}
}

func TestAutoTakeCreatorCase(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	c := b.untaken()
	ff := engine.FlowFacts{Active: &state.FlowVersion{Tree: "t"}, Local: flow.Local{Tree: "t"}}
	for _, tc := range []struct {
		creator, who string
		want         bool
	}{
		{"github:ana", "github:Ana", true},
		{"github:ana", "github:bob", false},
		{"", "github:ana", false},
		{"", "github:bob", false},
		{"", "", false},
	} {
		c.Creator = tc.creator
		if got := engine.FreeToTake(c, ff, tc.who, "here"); got != tc.want {
			t.Errorf("created by %q, free to take for %q = %v, want %v", tc.creator, tc.who, got, tc.want)
		}
	}
}

func TestManualTakeOfAnothersCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	card := b.cardBy(b.bobsCheckout())
	b.take(card)
	b.until(card, "done", is(state.Done))
}

func TestAutoTakeStepScopeOthersCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, "[[step]]\nid = \"a\"\nagents = [{ name = \"once\" }]\nnext = \"b\"\n"+
		"[[step]]\nid = \"b\"\nagents = [{ name = \"once\" }]\n")
	b.deps.Config.Consent = "step"
	card := b.cardBy(b.bobsCheckout())
	b.take(card)
	b.until(card, "idle in step b", func(c state.Card) bool { return c.Step == "b" && c.Status == state.Idle })
	b.tick()
	if d := b.takens(card); len(d) != 1 || d[0].Auto {
		t.Fatalf("taken = %+v, want only ana's by hand", d)
	}
	h := b.hold(card)
	want := "not yours: take it or assign it (`berimbau take " + card + "`) for step b"
	if h == nil || h.Reason != engine.HoldNeedsTake || h.Detail != want {
		t.Errorf("hold in step b = %+v, want %q", h, want)
	}
}

func TestNotYours(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep)
	bob := b.bobsCheckout()
	other := b.checkout()
	b.activate(other)
	anas, bobs := b.cardBy(b.deps), b.cardBy(bob)
	assigned, stopped, elsewhere := b.cardBy(b.deps), b.cardBy(bob), b.cardBy(bob)
	if _, err := b.engine().Assign(ctx, assigned, "github:bob", false); err != nil {
		t.Fatal(err)
	}
	if _, err := b.engine().Stop(ctx, stopped, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Open(other).Take(ctx, elsewhere); err != nil {
		t.Fatal(err)
	}
	check := func(autoTake bool) {
		t.Helper()
		b.deps.Config.AutoTake = autoTake
		items, err := b.engine().Inbox(ctx)
		if err != nil {
			t.Fatal(err)
		}
		details := map[string]string{}
		for _, it := range items {
			if it.Kind == "needs_take" {
				details[it.Card] = it.Detail
			}
		}
		for name, card := range map[string]string{"ana's": anas, "bob's": bobs, "assigned to bob": assigned,
			"stopped": stopped, "taken elsewhere": elsewhere} {
			v := b.view(card)
			want := autoTake && card == bobs
			said := v.Hold != nil && strings.HasPrefix(v.Hold.Detail, "not yours: take it or assign it")
			if v.NotYours != want || said != want || strings.HasPrefix(details[card], "not yours") != want {
				t.Errorf("auto_take %v, %s card: NotYours %v, hold %+v, inbox %q; want %v",
					autoTake, name, v.NotYours, v.Hold, details[card], want)
			}
		}
		if details[bobs] == "" {
			t.Errorf("bob's unowned card left ana's inbox: %v", details)
		}
	}
	check(true)
	check(false)
}

// ahead is a clock that runs this far in the future.
type ahead time.Duration

func (a ahead) Now() time.Time { return time.Now().Add(time.Duration(a)) }

// racer is one checkout's tick, held at the points in stops until told to go on.
type racer struct {
	e       *engine.Engine
	stops   []string
	reached chan string
	resume  chan struct{}
	done    chan engine.TickResult
}

func (r *racer) start(t *testing.T, stops ...string) {
	r.stops = stops
	r.reached, r.resume, r.done = make(chan string), make(chan struct{}), make(chan engine.TickResult, 1)
	engine.SetHook(r.e, func(point string) {
		if len(r.stops) > 0 && point == r.stops[0] {
			r.stops = r.stops[1:]
			r.reached <- point
			<-r.resume
		}
	})
	go func() {
		res, err := r.e.Tick(ctx)
		if err != nil || slices.ContainsFunc(res.Cards, func(c engine.CardTick) bool { return c.Err != nil }) {
			t.Errorf("tick: %+v, %v", res, err)
		}
		r.done <- res
	}()
}

// held waits until r's tick is at its next stop, and fails if it ends instead.
func (r *racer) held(t *testing.T) {
	t.Helper()
	select {
	case <-r.reached:
	case res := <-r.done:
		t.Fatalf("the tick ended before it reached %v: %+v", r.stops, res)
	case <-time.After(30 * time.Second):
		t.Fatalf("the tick never reached %v", r.stops)
	}
}

func TestTwoCheckoutsAutoTakeOneCard(t *testing.T) {
	t.Parallel()
	b := autoBench(t, soloStep+"next = \"review\"\n[[step]]\nid = \"review\"\ngate = \"human\"\n")
	other := b.checkout()
	// Two takes after one head may share a millisecond and sort by chance. In a race the
	// other checkout's clock is a minute past the card's id, so b's take always has the
	// earlier id. A lead over the wall clock is not enough: the board's ids run ahead of
	// it, past what the other checkout wrote before. b mints from a generator of its own:
	// the process's one also stays past the ids of other tests' later clocks.
	b.deps.IDs = ids.NewGen(ahead(0), rand.Reader)
	other.IDs = ids.NewGen(ahead(time.Minute), rand.Reader)
	racing := func(card string) engine.Deps {
		d := other
		at := ulid.Time(ulid.MustParse(card).Time())
		d.IDs = ids.NewGen(ahead(time.Until(at)+time.Minute), rand.Reader)
		return d
	}
	var ran []string
	const take, claim = "before auto take", "before claimed"
	// a, in b's checkout, holds the earlier event id.
	orders := []struct {
		name string
		run  func(a, c *racer) []engine.TickResult
	}{
		{"together", func(a, c *racer) []engine.TickResult {
			a.resume <- struct{}{}
			c.resume <- struct{}{}
			return []engine.TickResult{<-a.done, <-c.done}
		}},
		{"earlier id first", func(a, c *racer) []engine.TickResult {
			a.resume <- struct{}{}
			first := <-a.done
			c.resume <- struct{}{}
			return []engine.TickResult{first, <-c.done}
		}},
		{"earlier id appended after the claim", func(a, c *racer) []engine.TickResult {
			c.resume <- struct{}{}
			first := <-c.done
			a.resume <- struct{}{}
			return []engine.TickResult{first, <-a.done}
		}},
	}
	for round := range 4 {
		for _, order := range orders {
			card := b.untaken().ID
			a, c := &racer{e: engine.Open(b.deps)}, &racer{e: engine.Open(racing(card))}
			a.start(t, take)
			a.held(t)
			c.start(t, take)
			c.held(t)
			res := order.run(a, c)
			if got, _ := autoTook(res...); order.name != "together" && len(got) != 1 {
				t.Errorf("round %d, %s: %d ticks say they took the card, want 1", round, order.name, len(got))
			}
			ran = append(ran, card)
			raceEnds(t, b, other, card, ran)
		}
	}

	// Both read their own take as accepted; the later id wins the claim.
	card := b.untaken().ID
	a, c := &racer{e: engine.Open(b.deps)}, &racer{e: engine.Open(racing(card))}
	a.start(t, take, claim)
	a.held(t)
	c.start(t, take, claim)
	c.held(t)
	c.resume <- struct{}{}
	c.held(t)
	a.resume <- struct{}{}
	a.held(t)
	c.resume <- struct{}{}
	<-c.done
	a.resume <- struct{}{}
	<-a.done
	ran = append(ran, card)
	raceEnds(t, b, other, card, ran)
	if got, want := b.view(card).Card.Consent.Checkout, engine.ActorOf(engine.Open(other)).Checkout; got != want {
		t.Errorf("consent is in checkout %s, want the claim winner %s", got, want)
	}
}

// raceEnds ticks both checkouts until card waits at the gate after its one run.
func raceEnds(t *testing.T, b *bench, other engine.Deps, card string, ran []string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !b.view(card).Card.AtGate(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("card %s is stuck: %+v, hold %+v", card, b.view(card).Card, b.hold(card))
		}
		for _, d := range []engine.Deps{b.deps, other} {
			if _, err := engine.Open(d).Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	v := b.view(card)
	claims := 0
	for _, r := range v.Records {
		if r.Kind == event.Claimed {
			claims++
			if k := v.Card.Consent; k.Checkout != r.Actor.Checkout {
				t.Errorf("consent is in %s, the run was in %s", k.Checkout, r.Actor.Checkout)
			}
		}
	}
	if got := strings.Fields(b.read("invocations")); claims != 1 || !slices.Equal(got, ran) {
		t.Fatalf("%d claims; the agent ran for %v, want each of %v once", claims, got, ran)
	}
}

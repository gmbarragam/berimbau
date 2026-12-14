package engine_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/page"
	"berimbau/internal/proc"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

// crash is what the hook panics with: the process dies at that point.
type crash string

// survive runs f and swallows a crash, as the next process to start would.
func survive(f func()) (crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(crash); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	f()
	return false
}

// settle ticks, surviving crashes, until the card is quiet.
func (b *bench) settle(card string) state.Card {
	b.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		survive(func() { b.tick() })
		if c := b.view(card).Card; quiet(c) {
			return c
		}
		if time.Now().After(end) {
			b.t.Fatalf("card never got quiet: %+v", b.view(card).Card)
		}
	}
}

type scenario struct {
	name    string
	board   string
	scripts map[string]string
	drive   func(b *bench, card string)
	points  []string
}

const counter = `n=$(( $(cat "$OUT/$1" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/$1"`

var scenarios = []scenario{{
	name: "enter, two attempts, exit checks, next step",
	board: `
[[step]]
id = "build"
agents = [{ name = "builder" }]
enter = [{ check = "ready" }]
exit = [{ check = "review" }]
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "shipper" }]
`,
	scripts: map[string]string{
		"agents/builder": `echo build >> "$OUT/invocations"`,
		"agents/shipper": `echo ship >> "$OUT/invocations"`,
		"checks/ready":   "true",
		"checks/review":  "set -- reviews; " + counter + `; [ $n -gt 1 ] || { echo "fix X"; exit 1; }`,
	},
	drive: func(b *bench, card string) { b.settle(card) },
	points: []string{"before claimed", "after claimed", "materialized", "launched", "before run_started", "check launched",
		"before run_ended", "before check_result", "after check_result", "before step_entered", "before card_done"},
}, {
	name:  "a supervisor dies and the run resumes",
	board: "[[step]]\nid = \"work\"\nagents = [{ name = \"long\" }]\n",
	scripts: map[string]string{"agents/long": "set -- n; " + counter + `
echo long >> "$OUT/invocations"
[ $n -gt 1 ] && exit 0
echo ready > "$OUT/ready"
exec sleep 30`},
	drive: func(b *bench, card string) {
		var sup event.ProcID
		for end := time.Now().Add(20 * time.Second); sup.PID == 0; time.Sleep(20 * time.Millisecond) {
			survive(func() { b.tick() })
			if r := b.view(card).Card.Active; r != nil && r.Started != nil && b.read("ready") != "" {
				sup = r.Started.Supervisor
			}
			if time.Now().After(end) {
				b.t.Fatal("the agent never started")
			}
		}
		syscall.Kill(sup.PID, syscall.SIGKILL)
		eventually(b.t, "the supervisor to die", func() bool { return !proc.Alive(sys, sup) })
		b.settle(card)
	},
	points: []string{"before interrupted", "before resumed"},
}, {
	name:    "a person stops a live run",
	board:   "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n",
	scripts: map[string]string{"agents/sleeper": `echo sleeper >> "$OUT/invocations"; exec sleep 30`},
	drive: func(b *bench, card string) {
		b.until(card, "a running agent", agentRunning)
		survive(func() {
			if _, err := b.engine().Stop(ctx, card, ""); err != nil {
				b.t.Fatal(err)
			}
		})
		b.settle(card)
	},
	points: []string{"before signal", "before run_ended"},
}, {
	name:    "attempts run out",
	board:   "[[step]]\nid = \"work\"\nagents = [{ name = \"bad\" }]\nmax_attempts = 1\n",
	scripts: map[string]string{"agents/bad": `echo bad >> "$OUT/invocations"; exit 1`},
	drive:   func(b *bench, card string) { b.settle(card) },
	points:  []string{"before parked"},
}}

// retried runs a person's command again after a crash, as the person would, until
// its event of kind k is in the card's log.
func retried(b *bench, card string, k event.Kind, cmd func(e *engine.Engine) error) {
	count := func() (n int) {
		for _, got := range kinds(b.view(card)) {
			if got == k {
				n++
			}
		}
		return n
	}
	for before := count(); survive(func() {
		if err := cmd(b.engine()); err != nil {
			b.t.Fatal(err)
		}
	}) && count() == before; {
	}
}

// atAGate is a card whose agent ran and whose step waits for a person's decision.
const atAGate = `
[[step]]
id = "review"
agents = [{ name = "work" }]
gate = "human"
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "ship" }]
`

var gateScripts = map[string]string{"agents/work": `echo work >> "$OUT/invocations"`, "agents/ship": `echo ship >> "$OUT/invocations"`}

// The people commands crash after their event is appended, and reject also between its
// feedback file and its event; each converges once the person runs it again.
var peopleScenarios = []scenario{{
	name: "a person rejects, then approves", board: atAGate, scripts: gateScripts,
	drive: func(b *bench, card string) {
		b.settle(card)
		retried(b, card, event.Rejected, func(e *engine.Engine) error { _, err := e.Back(ctx, card, "use X", ""); return err })
		b.settle(card)
		retried(b, card, event.Approved, func(e *engine.Engine) error { _, err := e.Approve(ctx, card, ""); return err })
		b.settle(card)
	},
	points: []string{"before rejected", "before signal"},
}, {
	name: "a person approves", board: atAGate, scripts: gateScripts,
	drive: func(b *bench, card string) {
		b.settle(card)
		retried(b, card, event.Approved, func(e *engine.Engine) error { _, err := e.Approve(ctx, card, "lgtm"); return err })
		b.settle(card)
	},
	points: []string{"before signal"},
}, {
	name: "a person assigns, then approves", board: atAGate, scripts: gateScripts,
	drive: func(b *bench, card string) {
		b.settle(card)
		retried(b, card, event.Assigned, func(e *engine.Engine) error { _, err := e.Assign(ctx, card, "github:ana", true); return err })
		retried(b, card, event.Approved, func(e *engine.Engine) error { _, err := e.Approve(ctx, card, ""); return err })
		b.settle(card)
	},
	points: []string{"before signal"},
}}

// lostLaunch is how a crash between the claim and the supervisor recovers: the
// claimed run is interrupted as launch_lost and a fresh claim resumes it.
func lostLaunch(uncrashed []event.Kind) []event.Kind {
	i := slices.Index(uncrashed, event.RunStarted)
	return slices.Concat(uncrashed[:i], []event.Kind{event.Interrupted, event.Claimed, event.Resumed}, uncrashed[i+1:])
}

func TestCrashAtEveryBoundaryConverges(t *testing.T) {
	t.Parallel()
	for _, sc := range slices.Concat(scenarios, peopleScenarios) {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			run := func(t *testing.T, point string) (*bench, state.Card) {
				b := newBench(t, sc.board, sc.scripts)
				var hit atomic.Bool
				b.hook = func(p string) {
					if p == point && hit.CompareAndSwap(false, true) {
						panic(crash(p))
					}
				}
				c := b.newCard("")
				sc.drive(b, c.ID)
				if point != "" && !hit.Load() {
					t.Fatalf("the scenario never reached %q", point)
				}
				return b, b.view(c.ID).Card
			}
			ref, refCard := run(t, "")
			want := kinds(ref.view(refCard.ID))
			for _, point := range sc.points {
				t.Run(point, func(t *testing.T) {
					t.Parallel()
					b, c := run(t, point)
					wantKinds := want
					if point == "after claimed" || point == "materialized" {
						wantKinds = lostLaunch(want)
					}
					if got := kinds(b.view(c.ID)); !slices.Equal(got, wantKinds) {
						t.Errorf("events %v\nwant   %v", got, wantKinds)
					}
					if got, want := b.read("invocations"), ref.read("invocations"); got != want {
						t.Errorf("agents ran %q, uncrashed %q", got, want)
					}
					if c.Status != refCard.Status || c.Step != refCard.Step || len(c.Open) != 0 {
						t.Errorf("card %+v, uncrashed %+v", c, refCard)
					}
				})
			}
		})
	}
}

// outage is a store that can go down.
type outage struct {
	store.Pages
	down, writesDown atomic.Bool
}

func (o *outage) err(write bool) error {
	if o.down.Load() || write && o.writesDown.Load() {
		return fmt.Errorf("%w: connection refused", store.ErrUnavailable)
	}
	return nil
}

func (o *outage) Create(ctx context.Context, p store.NewPage) error {
	if err := o.err(true); err != nil {
		return err
	}
	return o.Pages.Create(ctx, p)
}

func (o *outage) List(ctx context.Context) ([]store.Summary, error) {
	if err := o.err(false); err != nil {
		return nil, err
	}
	return o.Pages.List(ctx)
}

func (o *outage) Latest(ctx context.Context, path string) (store.Version, error) {
	if err := o.err(false); err != nil {
		return store.Version{}, err
	}
	return o.Pages.Latest(ctx, path)
}

func TestRunEndedWhileTheStoreWasDownIsRecordedOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`})
	o := &outage{Pages: b.files}
	b.deps.Pages = o
	c := b.newCard("")
	r := b.until(c.ID, "a running agent", agentRunning).Active
	pages := func() int {
		rows, err := b.files.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	before := pages()
	unavailable := func() {
		t.Helper()
		if _, err := b.engine().Tick(ctx); !errors.Is(err, store.ErrUnavailable) {
			t.Fatalf("tick with the store down: %v", err)
		}
	}

	o.down.Store(true)
	unavailable()
	write(t, filepath.Join(b.out, "go"), "")
	eventually(t, "the run to end", func() bool { return !proc.Alive(sys, r.Started.Supervisor) })
	exit, err := contract.ReadExit(filepath.Join(b.root, ".berimbau", "runs", c.ID, r.ID))
	if err != nil {
		t.Fatal(err)
	}
	unavailable()
	o.down.Store(false)
	o.writesDown.Store(true)
	unavailable()
	if n := pages(); n != before {
		t.Fatalf("ticks against a store that was down wrote %d pages", n-before)
	}
	o.writesDown.Store(false)

	// The end time is the one the supervisor recorded while the store was down, not
	// the time the store came back. Compared with exit.json, not with this process's
	// clock: a wall clock can step back between two processes.
	b.settle(c.ID)
	ended := dataOf[event.RunEndedData](t, b.view(c.ID), event.RunEnded)
	if len(ended) != 1 || ended[0].Outcome != "done" || !ended[0].EndedAt.Equal(exit.EndedAt) {
		t.Fatalf("run_ended %+v, exit.json ended at %s", ended, exit.EndedAt)
	}
}

// TestTwoCheckoutsOnOneMachineLaunchOnce is two checkouts of one project under one
// machine name, sharing a store: separate run directories and locks, so only the
// consent and the claim keep them from launching twice, and neither may take the
// other's run for its own.
func TestTwoCheckoutsOnOneMachineLaunchOnce(t *testing.T) {
	t.Parallel()
	// The sleep holds the run open while the other checkout ticks: that is the race.
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"once\" }]\n",
		map[string]string{"agents/once": `echo "$BERIMBAU_CARD_ID" >> "$OUT/invocations"; sleep 0.3`})
	engines := []*engine.Engine{b.engine(), engine.Open(b.checkout())}
	var cards []string
	for range 5 {
		c := b.newCard("")
		cards = append(cards, c.ID)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, e := range engines {
			wg.Go(func() {
				<-start
				for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
					res, err := e.Tick(ctx)
					if err != nil || slices.ContainsFunc(res.Cards, func(c engine.CardTick) bool { return c.Err != nil }) {
						t.Errorf("tick: %+v, %v", res, err)
						return
					}
					if v, err := e.Card(ctx, c.ID); err != nil || quiet(v.Card) {
						return
					}
				}
				t.Errorf("card %s never got quiet", c.ID)
			})
		}
		close(start)
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}
		v := b.view(c.ID)
		want := []event.Kind{event.CardCreated, event.Taken, event.Claimed, event.RunStarted, event.RunEnded, event.CardDone}
		if got := kinds(v); !slices.Equal(got, want) {
			t.Fatalf("card %s: events %v, want %v", c.ID, got, want)
		}
		if ended := dataOf[event.RunEndedData](t, v, event.RunEnded); ended[0].Outcome != "done" {
			t.Fatalf("card %s: run_ended %+v", c.ID, ended[0])
		}
	}
	if got := strings.Fields(b.read("invocations")); !slices.Equal(got, cards) {
		t.Fatalf("the agent ran for cards %v, want each of %v once", got, cards)
	}
}

func TestStaleClaimantLaunchesNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"once\" }]\n",
		map[string]string{"agents/once": `echo x >> "$OUT/invocations"`})
	c := b.newCard("")
	staleSlot := c.NextSlot()
	a := b.engine()
	stale := b.engine()
	engine.DisableLock(stale)
	var moved atomic.Bool
	engine.SetHook(stale, func(point string) {
		if point != "before claimed" || !moved.CompareAndSwap(false, true) {
			return
		}
		if _, err := a.Move(ctx, c.ID, "work", "start over"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	})
	res, err := stale.Tick(ctx)
	if err != nil || len(res.Cards) != 1 || res.Cards[0].Err != nil {
		t.Fatalf("stale tick = %+v, %v", res, err)
	}
	rows, err := b.files.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(s store.Summary) bool { return s.Path == page.ClaimPath(c.ID, staleSlot) }) {
		t.Fatalf("the stale claim at %s was not created", staleSlot)
	}
	got := b.settle(c.ID)
	if n := strings.Count(b.read("invocations"), "x"); n != 1 || got.Status != state.Done || len(got.Open) != 0 {
		t.Fatalf("the agent ran %d times; card %+v", n, got)
	}
}

func TestCheckFeedbackStaysLocalAndWhole(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"fixer\" }]\nexit = [{ check = \"review\" }]\n", map[string]string{
		"agents/fixer": `[ -n "$BERIMBAU_FEEDBACK" ] && cat "$BERIMBAU_FEEDBACK" > "$OUT/feedback$BERIMBAU_ATTEMPT"; true`,
		"checks/review": "set -- reviews; " + counter + `
[ $n -gt 1 ] && exit 0
echo 'SESSION_TOKEN: is written to the log'
echo 'ana@example.com' >&2
exit 1`,
	})
	b.files.Scrub = page.Scrub
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if got, want := b.read("feedback2"), "SESSION_TOKEN: is written to the log\nana@example.com\n"; got != want {
		t.Fatalf("the second attempt's BERIMBAU_FEEDBACK held %q, want %q", got, want)
	}
	var stored []string
	for _, r := range b.view(c.ID).Records {
		if r.Kind == event.CheckResult && r.Text["output"] != "" {
			stored = append(stored, r.Text["output"])
		}
	}
	if len(stored) != 1 || strings.Contains(stored[0], "example.com") || strings.Contains(stored[0], "SESSION_TOKEN: is") {
		t.Fatalf("stored check output %q: want the redacted stdout and no stderr", stored)
	}
}

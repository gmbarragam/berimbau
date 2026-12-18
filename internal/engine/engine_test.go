package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
)

var (
	ctx = context.Background()
	ana = event.Actor{Kind: event.ActorHuman, ID: "github:ana", Machine: "laptop"}
)

type project struct {
	root  string
	pages store.Pages
	fake  *flowtest.Fake
	deps  engine.Deps
}

func newProject(t *testing.T) *project {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".berimbau", "board.toml"), []byte(board1), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	pages := &filestore.Store{Root: filepath.Join(root, ".berimbau", "store"), Author: "github:ana"}
	fake := flowtest.NewFake(board1)
	return &project{root: root, pages: pages, fake: fake, deps: engine.Deps{
		Pages: pages, IDs: ids.New(), Clock: ids.System(), Repo: fake,
		Config: &config.Config{Identity: "github:ana", Machine: "laptop", Consent: "card"},
		Root:   root, Board: b, Actor: ana,
	}}
}

func (p *project) engine() *engine.Engine { return engine.Open(p.deps) }

// localTree is the tree of the fake checkout's HEAD.
func localTree(f *flowtest.Fake) string {
	l, _ := f.Local(ctx)
	return l.Tree
}

func (p *project) pageCount(t *testing.T) int {
	t.Helper()
	rows, err := p.pages.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func (p *project) kinds(t *testing.T, card string) []event.Kind {
	t.Helper()
	v, err := p.engine().Card(ctx, card)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Kind
	for _, r := range v.Records {
		out = append(out, r.Kind)
	}
	return out
}

// onePage runs cmd and fails unless it wrote exactly one page.
func onePage[T any](t *testing.T, p *project, cmd func() (T, error)) T {
	t.Helper()
	before := p.pageCount(t)
	v, err := cmd()
	if err != nil {
		t.Fatal(err)
	}
	if n := p.pageCount(t) - before; n != 1 {
		t.Fatalf("the command wrote %d pages, want 1", n)
	}
	return v
}

// refused runs cmd and fails unless it errors, mentioning want, without writing.
func refused[T any](t *testing.T, p *project, want string, cmd func() (T, error)) {
	t.Helper()
	before := p.pageCount(t)
	if _, err := cmd(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want one mentioning %q", err, want)
	}
	if n := p.pageCount(t) - before; n != 0 {
		t.Fatalf("a refused command wrote %d pages", n)
	}
}

// TestEventsCarryEngineVersion: the Engine field of every event is engine.Version. It
// does not run in parallel: it sets the variable while no other test runs.
func TestEventsCarryEngineVersion(t *testing.T) {
	old := engine.Version
	engine.Version = "9.9.9"
	t.Cleanup(func() { engine.Version = old })
	p := newProject(t)
	c, err := p.engine().New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := p.engine().Card(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Records) == 0 {
		t.Fatal("no events")
	}
	for _, r := range v.Records {
		if r.Engine != "9.9.9" {
			t.Errorf("%s carries engine %q, want 9.9.9", r.Kind, r.Engine)
		}
	}
}

func TestNewIsIdleAtFirstStep(t *testing.T) {
	p := newProject(t)
	e := p.engine()
	c := onePage(t, p, func() (state.Card, error) { return e.New(ctx, "  fix the login  ", "steps to reproduce") })
	if c.Step != "plan" || c.Status != state.Idle || c.Phase != state.Enter || c.Title != "fix the login" || c.Body != "steps to reproduce" {
		t.Fatalf("card = %+v", c)
	}
	cards, err := e.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].Card.ID != c.ID || cards[0].Card.Status != state.Idle || cards[0].Card.Step != "plan" {
		t.Fatalf("status = %+v", cards)
	}
	v, err := e.Card(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := v.Records[0]
	want := ana
	want.Checkout = engine.ActorOf(e).Checkout
	if len(v.Records) != 1 || r.Kind != event.CardCreated || r.Actor != want || want.Checkout == "" || r.Author != "github:ana" || r.Flow != localTree(p.fake) {
		t.Fatalf("records = %+v", v.Records)
	}
	refused(t, p, "title", func() (state.Card, error) { return e.New(ctx, " ", "") })
}

func TestMove(t *testing.T) {
	p := newProject(t)
	e := p.engine()
	c, err := e.New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	refused(t, p, `no step "ship"`, func() (state.Card, error) { return e.Move(ctx, c.ID, "ship", "") })

	moved := onePage(t, p, func() (state.Card, error) { return e.Move(ctx, c.ID, "build", "plan agreed") })
	if moved.Step != "build" || moved.Status != state.Idle || moved.Epoch == c.Epoch {
		t.Fatalf("after move = %+v", moved)
	}

	// What tick would write when attempts run out: the card waits for a person.
	tick := &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0",
		Actor: event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "laptop"}}
	parked := tick.NewEvent(c.ID, moved.Head, event.Parked, "build", nil,
		event.ParkedData{Status: "awaiting_human", Reason: "attempts_exhausted"}, nil)
	if err := tick.Append(ctx, parked); err != nil {
		t.Fatal(err)
	}

	again := onePage(t, p, func() (state.Card, error) { return e.Move(ctx, c.ID, "build", "") })
	if again.Step != "build" || again.Status != state.Idle || again.Phase != state.Enter || again.Reason != "" || again.Attempts != 0 {
		t.Fatalf("moving to its own step should re-enter it: %+v", again)
	}
}

func TestStopAndCancel(t *testing.T) {
	p := newProject(t)
	e := p.engine()
	c, err := e.New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	stopped := onePage(t, p, func() (state.Card, error) { return e.Stop(ctx, c.ID, "waiting on design") })
	if stopped.Status != state.Stopped || stopped.Step != "plan" {
		t.Fatalf("after stop = %+v", stopped)
	}
	refused(t, p, "nothing to stop", func() (state.Card, error) { return e.Stop(ctx, c.ID, "") })

	resumed := onePage(t, p, func() (state.Card, error) { return e.Move(ctx, c.ID, "plan", "") })
	if resumed.Status != state.Idle {
		t.Fatalf("move after stop = %+v", resumed)
	}

	cancelled := onePage(t, p, func() (state.Card, error) { return e.Cancel(ctx, c.ID, "") })
	if cancelled.Status != state.Cancelled {
		t.Fatalf("after cancel = %+v", cancelled)
	}
	refused(t, p, "cancelled", func() (state.Card, error) { return e.Move(ctx, c.ID, "build", "") })
	refused(t, p, "cancelled", func() (state.Card, error) { return e.Stop(ctx, c.ID, "") })
	refused(t, p, "cancelled", func() (state.Card, error) { return e.Cancel(ctx, c.ID, "") })

	want := []event.Kind{event.CardCreated, event.Stopped, event.Moved, event.Cancelled}
	if got := p.kinds(t, c.ID); !slices.Equal(got, want) {
		t.Fatalf("log = %v, want %v", got, want)
	}
}

func TestCardRefs(t *testing.T) {
	p := newProject(t)
	e := p.engine()
	a, _ := e.New(ctx, "first", "")
	b, err := e.New(ctx, "second", "")
	if err != nil {
		t.Fatal(err)
	}
	// Ids made in the same millisecond differ only near the end: cut b's
	// prefix just past the first character that tells it from a.
	n := 1
	for strings.HasPrefix(a.ID, b.ID[:n]) {
		n++
	}
	v, err := e.Card(ctx, strings.ToUpper(b.ID[:n]))
	if err != nil || v.Card.ID != b.ID {
		t.Fatalf("Card(prefix) = %v, %v", v.Card.ID, err)
	}
	if _, err := e.Card(ctx, "0"); err == nil || !strings.Contains(err.Error(), "ambiguous") ||
		!strings.Contains(err.Error(), a.ID) || !strings.Contains(err.Error(), b.ID) {
		t.Fatalf("Card(0) = %v, want an ambiguity error naming both cards", err)
	}
	refused(t, p, "no card", func() (state.Card, error) { return e.Stop(ctx, "zzzz", "") })
}

func TestConcurrentCommandsSerialize(t *testing.T) {
	p := newProject(t)
	c, err := p.engine().New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { _, errs[i] = p.engine().Cancel(ctx, c.ID, "") })
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d cancels succeeded, want 1: each must fold the log the previous one wrote", ok)
	}
	if got := p.kinds(t, c.ID); !slices.Equal(got, []event.Kind{event.CardCreated, event.Cancelled}) {
		t.Fatalf("log = %v", got)
	}
}

func TestCommandsWaitForTheLock(t *testing.T) {
	p := newProject(t)
	c, err := p.engine().New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	release := holdLock(t, filepath.Join(p.root, ".berimbau", "runs", ".lock"))

	impatient := p.deps
	impatient.LockWait = 100 * time.Millisecond
	refused(t, p, "held", func() (state.Card, error) { return engine.Open(impatient).Stop(ctx, c.ID, "") })

	done := make(chan error)
	go func() { _, err := p.engine().Stop(ctx, c.ID, ""); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("Stop returned %v while the lock was held", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func holdLock(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	// LOCK_UN before Close, as lock.go releases: a child that a parallel test forks
	// shares the open file until it execs, and Close alone leaves the lock held by it.
	release := func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
	t.Cleanup(release)
	return release
}

type signals struct {
	p    *project
	t    *testing.T
	runs []string
	seen []event.Kind // the card's log when the signal came
}

func (s *signals) Signal(card string, run state.Run) error {
	s.runs = append(s.runs, run.ID)
	s.seen = s.p.kinds(s.t, card)
	return nil
}

func TestStopSignalsThisCheckoutsRunAfterTheEvent(t *testing.T) {
	for _, tc := range []struct {
		claimant string
		want     int
	}{{"this checkout", 1}, {"another checkout on this machine", 0}, {"another machine", 0}} {
		t.Run(tc.claimant, func(t *testing.T) {
			p := newProject(t)
			sig := &signals{p: p, t: t}
			p.deps.Signaler = sig
			e := p.engine()
			claimant := p.deps
			switch tc.claimant {
			case "another checkout on this machine":
				claimant.Root = t.TempDir()
			case "another machine":
				claimant.Actor.Machine = "desktop"
			}
			actor := engine.ActorOf(engine.Open(claimant))
			actor.Kind, actor.ID = event.ActorEngine, "engine"
			c, err := e.New(ctx, "a card", "")
			if err != nil {
				t.Fatal(err)
			}
			tick := &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0", Actor: actor}
			run := ids.New().New(c.Head)
			claim := tick.NewEvent(c.ID, c.Head, event.Claimed, "plan", &run,
				event.ClaimedData{Slot: c.NextSlot(), Agent: "planner", Attempt: 1}, nil)
			if _, err := tick.Claim(ctx, claim); err != nil {
				t.Fatal(err)
			}

			stopped, err := e.Stop(ctx, c.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			if stopped.Status != state.Stopped || stopped.Active != nil || len(stopped.Open) != 1 {
				t.Fatalf("after stop = %+v", stopped)
			}
			if len(sig.runs) != tc.want {
				t.Fatalf("signalled %v, want %d signal(s)", sig.runs, tc.want)
			}
			if tc.want == 1 && (sig.runs[0] != run || !slices.Equal(sig.seen, []event.Kind{event.CardCreated, event.Claimed, event.Stopped})) {
				t.Fatalf("signalled %v with log %v: the stop must be in the log first", sig.runs, sig.seen)
			}
		})
	}
}

// TestStopAndCancelWithoutABoard is a board.toml that no longer loads: a person can
// still read the board, stop the live run and cancel the card.
func TestStopAndCancelWithoutABoard(t *testing.T) {
	p := newProject(t)
	c, err := p.engine().New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	actor := engine.ActorOf(p.engine())
	actor.Kind, actor.ID = event.ActorEngine, "engine"
	tick := &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0", Actor: actor}
	run := ids.New().New(c.Head)
	claim := tick.NewEvent(c.ID, c.Head, event.Claimed, "plan", &run,
		event.ClaimedData{Slot: c.NextSlot(), Agent: "planner", Attempt: 1}, nil)
	if _, err := tick.Claim(ctx, claim); err != nil {
		t.Fatal(err)
	}

	sig := &signals{p: p, t: t}
	noBoard := p.deps
	noBoard.Board, noBoard.BoardErr = board.Unloaded(noBoard.Root), errors.New("board.toml does not load")
	noBoard.Signaler, noBoard.LockWait = sig, 100*time.Millisecond
	e := engine.Open(noBoard)

	if cards, err := e.Status(ctx); err != nil || len(cards) != 1 || cards[0].Card.ID != c.ID || cards[0].Card.Status != state.Running {
		t.Fatalf("status = %+v, %v", cards, err)
	}
	if v, err := e.Card(ctx, c.ID[:8]); err != nil || v.Card.ID != c.ID {
		t.Fatalf("card = %+v, %v", v.Card, err)
	}
	stopped := onePage(t, p, func() (state.Card, error) { return e.Stop(ctx, c.ID, "") })
	if stopped.Status != state.Stopped || !slices.Equal(sig.runs, []string{run}) {
		t.Fatalf("after stop = %+v, signalled %v", stopped, sig.runs)
	}
	cancelled := onePage(t, p, func() (state.Card, error) { return e.Cancel(ctx, c.ID, "") })
	if cancelled.Status != state.Cancelled {
		t.Fatalf("after cancel = %+v", cancelled)
	}

	holdLock(t, filepath.Join(p.root, ".berimbau", "runs", ".lock"))
	refused(t, p, "held", func() (state.Card, error) { return e.Cancel(ctx, c.ID, "") })
}

// TestChangeSignalsOnlyARunTheEventTookAway: a person's event that leaves the run
// active, such as taken, signals nothing; stop still signals the run once.
func TestChangeSignalsOnlyARunTheEventTookAway(t *testing.T) {
	p := newProject(t)
	sig := &signals{p: p, t: t}
	p.deps.Signaler = sig
	e := p.engine()
	c, err := e.New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	actor := engine.ActorOf(e)
	actor.Kind, actor.ID = event.ActorEngine, "engine"
	tick := &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0", Actor: actor}
	run := ids.New().New(c.Head)
	claim := tick.NewEvent(c.ID, c.Head, event.Claimed, "plan", &run,
		event.ClaimedData{Slot: c.NextSlot(), Agent: "planner", Attempt: 1}, nil)
	if _, err := tick.Claim(ctx, claim); err != nil {
		t.Fatal(err)
	}

	taken := onePage(t, p, func() (state.Card, error) {
		return engine.Change(ctx, e, c.ID, func(l *eventlog.Log, c state.Card) (event.Event, error) {
			return l.NewEvent(c.ID, c.Head, event.Taken, c.Step, nil, event.TakenData{Scope: "card", Flow: "f0", Epoch: c.Epoch}, nil), nil
		})
	})
	if taken.Consent == nil || taken.Active == nil || taken.Active.ID != run {
		t.Fatalf("after taken: Consent %+v, Active %+v; want the run still active", taken.Consent, taken.Active)
	}
	if len(sig.runs) != 0 {
		t.Fatalf("taken signalled %v: the run is still the card's", sig.runs)
	}
	if _, err := e.Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sig.runs, []string{run}) {
		t.Fatalf("stop signalled %v, want %s once", sig.runs, run)
	}
}

// TestCardRefsSkipBoardEvents: a board event's id is never taken for a card.
func TestCardRefsSkipBoardEvents(t *testing.T) {
	p := newProject(t)
	e := p.engine()
	c, err := e.New(ctx, "a card", "")
	if err != nil {
		t.Fatal(err)
	}
	l := &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: "0.1.0", Flow: "f0", Actor: ana}
	set := l.NewEvent("", "", event.FlowVersionSet, "", nil,
		event.FlowVersionSetData{Tree: strings.Repeat("a", 40), Commit: strings.Repeat("c", 40)}, nil)
	if err := l.Append(ctx, set); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Card(ctx, set.ID); err == nil || !strings.Contains(err.Error(), "no card") {
		t.Errorf("Card(board event id) = %v, want no card", err)
	}
	common := c.ID[:2]
	if !strings.HasPrefix(set.ID, common) {
		t.Fatalf("ids %s and %s share no prefix", c.ID, set.ID)
	}
	if v, err := e.Card(ctx, common); err != nil || v.Card.ID != c.ID {
		t.Errorf("Card(%q) = %v, %v; want the one card, not an ambiguity with the board event", common, v.Card.ID, err)
	}
	cards, err := e.Status(ctx)
	if err != nil || len(cards) != 1 {
		t.Errorf("status = %d cards, %v; want 1", len(cards), err)
	}
}

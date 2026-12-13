package engine_test

import (
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/state"
)

const (
	board1 = "[[step]]\nid = \"plan\"\nexit = []\nnext = \"build\"\n[[step]]\nid = \"build\"\n"
	board2 = board1 + "# t2\n"
	board3 = board1 + "# t3\n"
)

// sets counts the board's events.
func (p *project) sets(t *testing.T) int {
	t.Helper()
	h, err := p.log().LoadBoard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(h.Records)
}

func (p *project) log() *eventlog.Log {
	return &eventlog.Log{Pages: p.pages, IDs: ids.New(), Clock: ids.System(), Engine: engine.Version}
}

func (p *project) active(t *testing.T) *state.FlowVersion {
	t.Helper()
	h, err := p.log().LoadBoard(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return state.FoldBoard(h).Flow
}

func (p *project) update(t *testing.T) engine.UpdateReport {
	t.Helper()
	rep, err := p.engine().Update(ctx, yes)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// elsewhere is a second checkout of p's repository, over p's store.
func (p *project) elsewhere(t *testing.T) engine.Deps {
	d := p.deps
	d.Root, d.Repo = t.TempDir(), p.fake.Clone()
	return d
}

func since(calls []string, n int) []string { return calls[n:] }

func TestUpdateBootstraps(t *testing.T) {
	p := newProject(t)
	head := p.fake.Head()
	rep := onePage(t, p, func() (engine.UpdateReport, error) { return p.engine().Update(ctx, yes) })
	want := flow.Plan{Action: flow.Publish, To: flowtest.FakeTree(board1)}
	if rep.Plan != want || rep.Event == "" || rep.MinEngine != "" || rep.TooOld || rep.Diff == "" {
		t.Fatalf("report %+v, want plan %+v", rep, want)
	}
	if got := p.active(t); got == nil || got.Event != rep.Event || got.Tree != want.To || got.Commit != head || got.Prev != "" || got.By != "github:ana" {
		t.Fatalf("active %+v", got)
	}
	if slices.Contains(p.fake.Calls(), "FastForward") {
		t.Fatalf("a bootstrap at the upstream fast-forwarded: %v", p.fake.Calls())
	}
	again := p.update(t)
	if again.Plan != (flow.Plan{Action: flow.None, Reason: "flow up to date (" + flow.Short(want.To) + ")"}) || p.sets(t) != 1 {
		t.Fatalf("a second update: %+v, %d sets", again, p.sets(t))
	}
}

func TestUpdateBootstrapBehindFastForwards(t *testing.T) {
	p := newProject(t)
	pushed := p.fake.Push(board2)
	rep := p.update(t)
	if rep.Plan != (flow.Plan{Action: flow.Publish, FastForward: true, To: flowtest.FakeTree(board2)}) || p.fake.Head() != pushed {
		t.Fatalf("report %+v, head %s, want %s", rep, p.fake.Head(), pushed)
	}
	if got := p.active(t); got.Tree != flowtest.FakeTree(board2) || got.Commit != pushed {
		t.Fatalf("active %+v", got)
	}
}

func TestUpdatePublishes(t *testing.T) {
	p := newProject(t)
	p.update(t)
	pushed := p.fake.Push("min_engine = \"0.1.0\"\n" + board2)
	tree := flowtest.FakeTree("min_engine = \"0.1.0\"\n" + board2)
	rep := p.update(t)
	if rep.Plan != (flow.Plan{Action: flow.Publish, FastForward: true, From: flowtest.FakeTree(board1), To: tree}) || rep.MinEngine != "0.1.0" || rep.TooOld {
		t.Fatalf("report %+v", rep)
	}
	got := p.active(t)
	if got.Tree != tree || got.Commit != pushed || got.Prev != flowtest.FakeTree(board1) || got.MinEngine != "0.1.0" || p.fake.Head() != pushed {
		t.Fatalf("active %+v, head %s", got, p.fake.Head())
	}
}

// TestUpdatePulls: another checkout published the upstream's flow; this one only
// fast-forwards, and writes nothing.
func TestUpdatePulls(t *testing.T) {
	p := newProject(t)
	p.update(t)
	p.fake.Push(board2)
	if _, err := engine.Open(p.elsewhere(t)).Update(ctx, yes); err != nil {
		t.Fatal(err)
	}
	rep := onePageless(t, p, func() (engine.UpdateReport, error) { return p.engine().Update(ctx, yes) })
	if rep.Plan != (flow.Plan{Action: flow.Pull, FastForward: true, From: flowtest.FakeTree(board1), To: flowtest.FakeTree(board2)}) || rep.Event != "" {
		t.Fatalf("report %+v", rep)
	}
	if l, _ := p.fake.Local(ctx); l.Tree != flowtest.FakeTree(board2) {
		t.Fatalf("local %+v after the pull", l)
	}
}

func TestUpdateRefusesADivergedBranch(t *testing.T) {
	p := newProject(t)
	p.update(t)
	p.fake.CommitLocal(board3)
	p.fake.Push(board2)
	n := len(p.fake.Calls())
	refused(t, p, "branch has diverged from upstream: merge or rebase by hand", func() (engine.UpdateReport, error) {
		return p.engine().Update(ctx, yes)
	})
	if calls := since(p.fake.Calls(), n); slices.Contains(calls, "FastForward") {
		t.Fatalf("a diverged branch was fast-forwarded: %v", calls)
	}
}

// TestUpdateRefusesARollback: the upstream was reset behind the active flow.
func TestUpdateRefusesARollback(t *testing.T) {
	p := newProject(t)
	first := p.fake.Head()
	p.update(t)
	p.fake.Push(board2)
	if _, err := engine.Open(p.elsewhere(t)).Update(ctx, yes); err != nil {
		t.Fatal(err)
	}
	p.fake.ResetUpstream(first)
	refused(t, p, "upstream is behind the active flow: refusing to roll the board back", func() (engine.UpdateReport, error) {
		return p.engine().Update(ctx, yes)
	})
}

// TestUpdateAfterAHistoryRewrite: the upstream's history was rewritten, so the active
// flow's commit is in neither history. update says so and publishes the upstream's flow
// once the person confirms, instead of refusing forever (seen 2026-12-11 on this board).
func TestUpdateAfterAHistoryRewrite(t *testing.T) {
	p := newProject(t)
	p.update(t)
	old := p.active(t).Commit
	rewritten := p.fake.Rewrite(board2)
	rep := p.update(t)
	want := flow.Plan{Action: flow.Publish, From: flowtest.FakeTree(board1), To: flowtest.FakeTree(board2),
		Reason: "the active flow's commit " + flow.Short(old) + " is not in upstream's history (rewritten?): publishing replaces it"}
	if rep.Plan != want || rep.Event == "" {
		t.Fatalf("report %+v", rep)
	}
	if got := p.active(t); got.Commit != rewritten || got.Tree != flowtest.FakeTree(board2) {
		t.Fatalf("active %+v", got)
	}
}

func TestUpdateDeclinedChangesNothing(t *testing.T) {
	p := newProject(t)
	p.update(t)
	head := p.fake.Head()
	p.fake.Push(board2)
	n := len(p.fake.Calls())
	var shown engine.UpdateReport
	rep := onePageless(t, p, func() (engine.UpdateReport, error) {
		return p.engine().Update(ctx, func(r engine.UpdateReport) (bool, error) { shown = r; return false, nil })
	})
	if !rep.Declined || shown.Diff == "" || shown.Plan.Action != flow.Publish || p.fake.Head() != head {
		t.Fatalf("report %+v, shown %+v, head moved: %v", rep, shown, p.fake.Head() != head)
	}
	if calls := since(p.fake.Calls(), n); slices.Contains(calls, "FastForward") {
		t.Fatalf("a declined update fast-forwarded: %v", calls)
	}
	refused(t, p, "no terminal", func() (engine.UpdateReport, error) {
		return p.engine().Update(ctx, func(engine.UpdateReport) (bool, error) { return false, errors.New("no terminal") })
	})
}

// TestUpdateCrashAfterTheFastForwardConverges: local == upstream != active after the
// crash, and a rerun publishes without pulling.
func TestUpdateCrashAfterTheFastForwardConverges(t *testing.T) {
	p := newProject(t)
	p.update(t)
	pushed := p.fake.Push(board2)
	e := p.engine()
	engine.SetHook(e, func(point string) {
		if point == "before flow_version_set" {
			panic(crash(point))
		}
	})
	if !survive(func() { e.Update(ctx, yes) }) {
		t.Fatal("the update never reached the publish")
	}
	if p.fake.Head() != pushed || p.sets(t) != 1 {
		t.Fatalf("after the crash: head %s, %d sets; want the fast-forward and no new set", p.fake.Head(), p.sets(t))
	}
	n := len(p.fake.Calls())
	rep := onePage(t, p, func() (engine.UpdateReport, error) { return p.engine().Update(ctx, yes) })
	if rep.Plan != (flow.Plan{Action: flow.Publish, From: flowtest.FakeTree(board1), To: flowtest.FakeTree(board2)}) {
		t.Fatalf("rerun %+v", rep)
	}
	if calls := since(p.fake.Calls(), n); slices.Contains(calls, "FastForward") {
		t.Fatalf("the rerun fast-forwarded again: %v", calls)
	}
	if got := p.active(t); got.Tree != flowtest.FakeTree(board2) || got.Event != rep.Event {
		t.Fatalf("active %+v", got)
	}
}

// TestTwoUpdatesRace: two checkouts publish the same upstream at once. The lower id
// wins; the other's set is ignored and its update says to run again.
func TestTwoUpdatesRace(t *testing.T) {
	p := newProject(t)
	p.update(t)
	p.fake.Push(board2)
	other := engine.Open(p.elsewhere(t))
	e := p.engine()
	var won atomic.Value
	engine.SetHook(e, func(point string) {
		if point != "before flow_version_set" || won.Load() != nil {
			return
		}
		rep, err := other.Update(ctx, yes)
		if err != nil {
			t.Error(err)
		}
		won.Store(rep.Event)
	})
	_, err := e.Update(ctx, yes)
	want := "flow " + flow.Short(flowtest.FakeTree(board2)) + " was set by github:ana first: run `berimbau update` again"
	if err == nil || err.Error() != want {
		t.Fatalf("the slower update: %v, want %q", err, want)
	}
	if got := p.active(t); got == nil || got.Event != won.Load() || got.Tree != flowtest.FakeTree(board2) {
		t.Fatalf("active %+v, want the faster update's %v", got, won.Load())
	}
	if again := p.update(t); again.Plan.Action != flow.None {
		t.Fatalf("the rerun: %+v", again)
	}
}

// onePageless runs cmd and fails unless it succeeds without writing a page.
func onePageless[T any](t *testing.T, p *project, cmd func() (T, error)) T {
	t.Helper()
	before := p.pageCount(t)
	v, err := cmd()
	if err != nil {
		t.Fatal(err)
	}
	if n := p.pageCount(t) - before; n != 0 {
		t.Fatalf("the command wrote %d pages, want none", n)
	}
	return v
}

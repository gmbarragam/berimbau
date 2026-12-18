package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
)

// repoCounting is a Repo that counts its Local calls and fails them when failing is set.
type repoCounting struct {
	flow.Repo
	locals  atomic.Int64
	failing atomic.Bool
}

var errLocalGone = errors.New("the checkout cannot be read")

func (r *repoCounting) Local(ctx context.Context) (flow.Local, error) {
	r.locals.Add(1)
	if r.failing.Load() {
		return flow.Local{}, errLocalGone
	}
	return r.Repo.Local(ctx)
}

// edited is a waitBench whose hook runs edit at the check wait and then lets the check end.
func editedDuringCheckWait(t *testing.T, edit func(b *bench)) (*bench, string) {
	t.Helper()
	b, card := waitBenchSaying(t, slowCheck)
	b.hook = func(point string) {
		if point == "check wait" {
			edit(b)
			write(t, filepath.Join(b.out, "check"), "")
		}
	}
	return b, card
}

func claims(b *bench, card string) []event.Event {
	var out []event.Event
	for _, r := range b.view(card).Records {
		if r.Kind == event.Claimed {
			out = append(out, r.Event)
		}
	}
	return out
}

func TestAgentEditedDuringACheckWaitIsHeldNotRun(t *testing.T) {
	t.Parallel()
	b, card := editedDuringCheckWait(t, func(b *bench) { b.fake.SetDirty(true) })
	b.tick()
	if got := claims(b, card); len(got) != 0 {
		t.Fatalf("%d claimed events after an edit during the check wait, want none", len(got))
	}
	if h := b.hold(card); h == nil || h.Reason != engine.HoldFlowDirty {
		t.Fatalf("hold = %+v, want flow_dirty", h)
	}
}

func TestFlowCommittedDuringACheckWaitIsClaimedOnTheNewTree(t *testing.T) {
	t.Parallel()
	next := slowPR + "\n# edited during the wait\n"
	b, card := editedDuringCheckWait(t, func(b *bench) { b.fake.CommitLocal(next) })
	b.tick()
	old := flowtest.FakeTree(slowPR)
	for _, c := range claims(b, card) {
		if c.Flow == old {
			t.Fatalf("a claim carries the tree from before the wait: %s", c.Flow)
		}
		if c.Flow != flowtest.FakeTree(next) {
			t.Fatalf("claim flow %s, want the committed tree", c.Flow)
		}
	}
	if len(claims(b, card)) == 0 {
		if h := b.hold(card); h == nil || h.Reason != engine.HoldFlowOutdated {
			t.Fatalf("no claim and hold = %+v, want flow_outdated", h)
		}
	}
}

func TestFlowUnchangedDuringAWaitStillClaims(t *testing.T) {
	t.Parallel()
	b, card := editedDuringCheckWait(t, func(*bench) {})
	b.tick()
	got := claims(b, card)
	if len(got) != 1 || got[0].Flow != flowtest.FakeTree(slowPR) {
		t.Fatalf("claims = %+v, want one on the board's tree", got)
	}
}

func TestFlowRevertedDuringAWaitRuns(t *testing.T) {
	t.Parallel()
	b, card := editedDuringCheckWait(t, func(b *bench) { b.fake.SetDirty(true); b.fake.SetDirty(false) })
	b.tick()
	got := claims(b, card)
	if len(got) != 1 || got[0].Flow != flowtest.FakeTree(slowPR) {
		t.Fatalf("claims = %+v, want one on the clean tree", got)
	}
}

func TestFlowEditedDuringAWorkspaceHookIsHeld(t *testing.T) {
	t.Parallel()
	b := gatedBench(t, "")
	c := b.newCard("")
	ch := b.tickInBackground()
	b.hookStarted()
	b.fake.SetDirty(true)
	b.endHook(ch)
	if got := claims(b, c.ID); len(got) != 0 {
		t.Fatalf("%d claimed events after an edit during the hook, want none", len(got))
	}
	if h := b.hold(c.ID); h == nil || h.Reason != engine.HoldFlowDirty {
		t.Fatalf("hold = %+v, want flow_dirty", h)
	}
}

func TestFlowReadErrorAfterAWaitStopsTheCard(t *testing.T) {
	t.Run("check wait", func(t *testing.T) {
		t.Parallel()
		repo := &repoCounting{}
		b, card := editedDuringCheckWait(t, func(*bench) { repo.failing.Store(true) })
		repo.Repo, b.deps.Repo = b.deps.Repo, repo
		res, err := b.engine().Tick(ctx)
		got := err
		for _, c := range res.Cards {
			got = errors.Join(got, c.Err)
		}
		if !errors.Is(got, errLocalGone) {
			t.Fatalf("tick = %+v, %v; want the read error", res, err)
		}
		repo.failing.Store(false)
		if n := len(claims(b, card)); n != 0 {
			t.Fatalf("%d claims after the flow could not be read", n)
		}
	})
	t.Run("workspace hook", func(t *testing.T) {
		t.Parallel()
		b := gatedBench(t, "")
		repo := &repoCounting{Repo: b.deps.Repo}
		b.deps.Repo = repo
		c := b.newCard("")
		ch := b.tickInBackground()
		b.hookStarted()
		repo.failing.Store(true)
		b.releaseHook()
		o := <-ch
		repo.failing.Store(false)
		got := o.err
		for _, cr := range o.res.Cards {
			got = errors.Join(got, cr.Err)
		}
		if !errors.Is(got, errLocalGone) || !strings.Contains(got.Error(), "cannot read the board after a workspace hook") {
			t.Fatalf("tick = %+v, %v; want the read error wrapped in errRefold", o.res, o.err)
		}
		if n := len(claims(b, c.ID)); n != 0 {
			t.Fatalf("%d claims after the flow could not be read", n)
		}
		if _, err := os.Stat(recordedWorkspace(b, c.ID)); err == nil {
			t.Error("a workspace was recorded after the read failed")
		}
	})
}

// BenchmarkAfterWait times a tick whose card waits for an inline enter check: the
// tick's path through waitCheck and afterWait (the refold and the flow read). Setting
// the bench up is outside the timer.
func BenchmarkAfterWait(b *testing.B) {
	for b.Loop() {
		b.StopTimer()
		bn, card := waitBenchSaying(b, "exit 0")
		e := bn.engine()
		b.StartTimer()
		if _, err := e.Tick(ctx); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		if n := len(claims(bn, card)); n != 1 {
			b.Fatalf("%d claims, want the tick to pass the wait and claim once", n)
		}
		b.StartTimer()
	}
}

// TestFlowIsReadOncePerWait counts the tick's reads of the checkout's flow: one at the
// start, and one more after each wait.
func TestFlowIsReadOncePerWait(t *testing.T) {
	t.Run("no wait", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, slowPR, map[string]string{"agents/wait": waiting, "checks/slow": slowCheck})
		repo := &repoCounting{Repo: b.deps.Repo}
		b.deps.Repo = repo
		b.tick()
		if n := repo.locals.Load(); n != 1 {
			t.Fatalf("%d reads in a tick with no card, want 1", n)
		}
	})
	t.Run("one wait", func(t *testing.T) {
		t.Parallel()
		repo := &repoCounting{}
		b, _ := editedDuringCheckWait(t, func(*bench) {})
		repo.Repo, b.deps.Repo = b.deps.Repo, repo
		b.tick()
		if n := repo.locals.Load(); n != 2 {
			t.Fatalf("%d reads in a tick with one wait, want 2", n)
		}
	})
}

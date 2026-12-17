package engine_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
)

// newer is the board a later commit holds: gated with one more line.
func newer(n string) string { return gated + "\n# revision " + n + "\n" }

// flowBench is a bench whose board is gated and active.
func flowBench(t *testing.T) *bench {
	t.Helper()
	return newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
}

func (b *bench) fetch() {
	b.t.Helper()
	if err := engine.Open(b.deps).FetchUpstream(ctx); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) seen() engine.Overview {
	b.t.Helper()
	o, err := engine.Open(b.deps).Overview(ctx, false)
	if err != nil {
		b.t.Fatal(err)
	}
	return o
}

// flowItems are the flow_behind items of d's inbox.
func (b *bench) flowItems(d engine.Deps) []engine.InboxItem {
	b.t.Helper()
	items, err := engine.Open(d).Inbox(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return slices.DeleteFunc(items, func(i engine.InboxItem) bool { return i.Kind != "flow_behind" })
}

func (b *bench) tell() []string {
	b.t.Helper()
	warnings, err := engine.Open(b.deps).NotifyFlowBehind(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return warnings
}

func TestFlowBehindAfterUpstreamChangesFlow(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	if got := b.seen().FlowBehind; got != nil {
		t.Fatalf("behind before any push: %+v", got)
	}
	b.fake.Push(newer("1"))
	b.fake.Push(newer("2"))
	got := b.seen().FlowBehind
	if got == nil || got.Upstream != "origin/main" || got.Commits != 2 || got.Tree == "" {
		t.Fatalf("behind = %+v, want 2 commits of origin/main", got)
	}
	want := "flow behind origin/main: 2 commits change .berimbau/; run berimbau update"
	if got.Line() != want {
		t.Fatalf("line = %q, want %q", got.Line(), want)
	}
}

func TestFlowBehindIgnoresCommitsOutsideFlow(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.fake.Push(gated) // a new commit with the same .berimbau/
	if got := b.seen().FlowBehind; got != nil {
		t.Fatalf("behind = %+v", got)
	}
}

func TestFlowBehindNotShown(t *testing.T) {
	t.Parallel()
	for name, arrange := range map[string]func(*bench){
		"no upstream": func(b *bench) { b.fake.Push(newer("1")); b.fake.DropUpstream() },
		"upstream behind the active flow": func(b *bench) {
			old := b.fake.Head()
			b.fake.Push(newer("1"))
			b.activate(b.deps)
			b.fake.ResetUpstream(old)
		},
		"upstream without .berimbau": func(b *bench) {
			b.fake.Push(newer("1"))
			b.fake.Fail("Upstream", errors.New("no .berimbau/"))
		},
		"git error":          func(b *bench) { b.fake.Push(newer("1")); b.fake.Fail("Commits", errors.New("git broke")) },
		"change then revert": func(b *bench) { b.fake.Push(newer("1")); b.fake.Push(gated) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := flowBench(t)
			arrange(b)
			if got := b.seen().FlowBehind; got != nil {
				t.Fatalf("behind = %+v", got)
			}
		})
	}
	t.Run("no active flow", func(t *testing.T) {
		t.Parallel()
		p := newProject(t)
		p.fake.Push("changed")
		o, err := p.engine().Overview(ctx, false)
		if err != nil || o.FlowBehind != nil {
			t.Fatalf("behind = %+v, %v", o.FlowBehind, err)
		}
	})
}

func TestFlowBehindClearedByUpdate(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.fake.Push(newer("1"))
	b.fake.Fail("Fetch", errors.New("offline"))
	if err := engine.Open(b.deps).FetchUpstream(ctx); err == nil {
		t.Fatal("the failed fetch was not returned")
	}
	if o := b.seen(); o.FlowBehind == nil || o.FetchFailed == nil || len(b.flowItems(b.deps)) != 1 {
		t.Fatalf("before update: %+v %+v", o.FlowBehind, o.FetchFailed)
	}
	b.fake.Fail("Fetch", nil)
	b.activate(b.deps)
	if o := b.seen(); o.FlowBehind != nil || o.FetchFailed != nil {
		t.Fatalf("after update: %+v %+v", o.FlowBehind, o.FetchFailed)
	}
	if items := b.flowItems(b.deps); len(items) != 0 {
		t.Fatalf("after update the inbox still has %+v", items)
	}
}

func TestFetchUpstreamFailureKeepsLastWorked(t *testing.T) {
	t.Parallel()
	offline := errors.New("offline")
	fail := func(b *bench) {
		b.fake.Fail("Fetch", offline)
		if err := engine.Open(b.deps).FetchUpstream(ctx); !errors.Is(err, offline) {
			b.t.Fatalf("error = %v, want the fetch's", err)
		}
	}
	never := flowBench(t)
	fail(never)
	if f := never.seen().FetchFailed; f == nil || f.Upstream != "origin/main" || !f.Worked.IsZero() {
		t.Fatalf("a first failure: %+v", f)
	}

	b := flowBench(t)
	b.fetch()
	fail(b)
	first := b.seen().FetchFailed
	if first == nil || first.Worked.IsZero() {
		t.Fatalf("after a success then a failure: %+v", first)
	}
	fail(b)
	if again := b.seen().FetchFailed; again == nil || !again.Worked.Equal(first.Worked) {
		t.Fatalf("a second failure moved the last success: %+v", again)
	}
	b.fake.Fail("Fetch", nil)
	b.fetch()
	if f := b.seen().FetchFailed; f != nil {
		t.Fatalf("after a later success: %+v", f)
	}
}

func TestStatusAndInboxDoNotFetch(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.fake.Push(newer("1"))
	b.fetch()
	fetches := func() (n int) {
		for _, c := range b.fake.Calls() {
			if c == "Fetch" {
				n++
			}
		}
		return n
	}
	before := fetches()
	b.seen()
	b.flowItems(b.deps)
	if n := fetches() - before; n != 0 {
		t.Fatalf("status and inbox fetched %d times", n)
	}
}

func TestInboxListsFlowBehindOnce(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	for range 3 {
		b.newCard("")
	}
	b.fake.Push(newer("1"))
	if items := b.flowItems(b.deps); len(items) != 0 {
		t.Fatalf("with no upstream.json: %+v", items)
	}
	b.fetch()
	items := b.flowItems(b.deps)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want one", items)
	}
	it := items[0]
	if it.Card != "" || it.Title != "" || it.Step != "" || it.Owner != "" || it.Reason != "flow_behind" || it.Since == "" ||
		it.Detail != "flow behind origin/main: 1 commit changes .berimbau/; run berimbau update" {
		t.Fatalf("item = %+v", it)
	}
	b.fetch()
	if again := b.flowItems(b.deps); len(again) != 1 || again[0].Since != it.Since {
		t.Fatalf("a fetch of the same tree moved the item: %+v", again)
	}
	if other := b.flowItems(b.as("bob", b.deps)); len(other) != 0 {
		t.Fatalf("another identity got %+v", other)
	}
	write(t, filepath.Join(b.root, ".berimbau", "runs", "upstream.json"), "{not json")
	if items := b.flowItems(b.deps); len(items) != 0 {
		t.Fatalf("with a corrupt upstream.json: %+v", items)
	}
}

func TestNotifyFlowBehindOncePerTree(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.deps.Config.Notifiers = []config.Notifier{b.notifier("desk")}
	b.tell()
	if got := b.got("desk"); len(got) != 0 {
		t.Fatalf("not behind, yet desk got %+v", got)
	}
	b.fake.Push(newer("1"))
	b.fetch()
	b.tell()
	b.tell() // a new Engine on the same root, as after a serve restart
	got := b.got("desk")
	if len(got) != 1 {
		t.Fatalf("desk got %d deliveries, want 1: %+v", len(got), got)
	}
	d := got[0]
	since := b.flowItems(b.deps)[0].Since
	if d.Why != "board" || d.Card != nil || d.Event.Kind != event.FlowBehind || d.Event.ID != since ||
		d.Event.Actor.Kind != event.ActorEngine || !strings.Contains(string(d.Event.Data), `"commits":1`) {
		t.Fatalf("desk got %+v", d)
	}
	b.fake.Push(newer("2"))
	b.fetch()
	b.tell()
	b.tell()
	if got := b.got("desk"); len(got) != 2 {
		t.Fatalf("after a new tree desk got %d deliveries, want 2", len(got))
	}
}

// TestFlowBehindNamesItsBoard: flow_behind has no card, and still says its board.
func TestFlowBehindNamesItsBoard(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	out := filepath.Join(b.out, "told")
	b.deps.Config.Notifiers = []config.Notifier{b.boardRecorder(out)}
	b.fake.Push(newer("1"))
	b.fetch()
	b.tell()
	got := records(t, out)
	if len(got) != 1 || got[0].Card != nil || got[0].Event.Kind != event.FlowBehind {
		t.Fatalf("got %+v, want one flow_behind with no card", got)
	}
	toldItsBoard(t, got[0], boards.Real(b.root))
}

func TestNotifyFlowBehindFailureNotRetried(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	runs := filepath.Join(b.out, "runs")
	bad := b.script("bad", "echo x >> '"+runs+"'\nexit 1")
	bad.Timeout = 5 * time.Second
	b.deps.Config.Notifiers = []config.Notifier{bad}
	b.fake.Push(newer("1"))
	b.fetch()
	if w := b.tell(); len(w) != 1 {
		t.Fatalf("warnings = %v, want one", w)
	}
	if w := b.tell(); len(w) != 0 {
		t.Fatalf("second pass warnings = %v", w)
	}
	if got := b.read("runs"); got != "x\n" {
		t.Fatalf("the notifier ran %q, want once", got)
	}
}

func TestNotifyFlowBehindRespectsKinds(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.fake.Push(newer("1"))
	b.fetch()
	told := filepath.Join(b.root, ".berimbau", "runs", "notify", "flow-behind")
	for name, ns := range map[string][]config.Notifier{
		"no notifiers": nil,
		"parked only":  {b.notifier("parked", event.Parked)},
	} {
		b.deps.Config.Notifiers = ns
		b.tell()
		if _, err := os.Stat(told); err == nil {
			t.Fatalf("%s: %s was written", name, told)
		}
	}
	if got := b.got("parked"); len(got) != 0 {
		t.Fatalf("parked got %+v", got)
	}
	b.deps.Config.Notifiers = []config.Notifier{b.notifier("flow", event.FlowBehind)}
	b.tell()
	if got := b.got("flow"); len(got) != 1 {
		t.Fatalf("flow got %+v, want one", got)
	}
}

func TestApproveWithoutCardSkipsFlowBehind(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	b.fake.Push(newer("1"))
	b.fetch()
	if _, err := engine.Open(b.deps).Waiting(ctx); err == nil || !strings.Contains(err.Error(), "no card waits for you") {
		t.Fatalf("with only the flow item: %v", err)
	}
	c := b.newCard("")
	b.park(c.ID, "awaiting_human", "gate")
	if len(b.flowItems(b.deps)) != 1 {
		t.Fatal("the flow item is gone")
	}
	if got, err := engine.Open(b.deps).Waiting(ctx); err != nil || got != c.ID {
		t.Fatalf("Waiting = %q, %v, want %s", got, err, c.ID)
	}
}

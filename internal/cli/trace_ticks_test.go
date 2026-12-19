package cli_test

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/spantrace"
)

const checked = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"fine\" }]\n"

func byName(spans []span, name string) []span {
	var out []span
	for _, s := range spans {
		if s.Name == name {
			out = append(out, s)
		}
	}
	return out
}

func byID(spans []span) map[uint64]span {
	m := map[uint64]span{}
	for _, s := range spans {
		m[s.ID] = s
	}
	return m
}

// parentIs fails unless every span named child has a parent named parent.
func parentIs(t *testing.T, spans []span, child, parent string) {
	t.Helper()
	got := byName(spans, child)
	if len(got) == 0 {
		t.Errorf("no %s span", child)
	}
	m := byID(spans)
	for _, s := range got {
		if m[s.Parent].Name != parent {
			t.Errorf("%s (id %d) has parent %q, want %q", child, s.ID, m[s.Parent].Name, parent)
		}
	}
}

// under reports whether s has an ancestor with id root.
func under(m map[uint64]span, s span, root uint64) bool {
	for i := 0; i < 50 && s.Parent != 0; i++ {
		if s.Parent == root {
			return true
		}
		s = m[s.Parent]
	}
	return false
}

// coverage is the share of the span id's duration that its children's intervals cover.
func coverage(spans []span, id uint64) float64 {
	m := byID(spans)
	root := m[id]
	type iv struct{ a, b int64 }
	var ivs []iv
	for _, s := range spans {
		if s.Parent == id {
			ivs = append(ivs, iv{max(s.Start, root.Start), min(s.Start+s.Dur, root.Start+root.Dur)})
		}
	}
	slices.SortFunc(ivs, func(x, y iv) int { return int(x.a - y.a) })
	var covered, end int64
	end = root.Start
	for _, v := range ivs {
		a := max(v.a, end)
		if v.b > a {
			covered += v.b - a
			end = v.b
		}
	}
	return float64(covered) / float64(max(root.Dur, 1))
}

func TestTraceTickSpansAndParents(t *testing.T) {
	p := newProject(t, checked, map[string]string{"agents/ok": "true", "checks/fine": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "hello")
	dir := traceFresh(t)
	var spans []span
	for end := time.Now().Add(30 * time.Second); len(byName(spans, "check")) == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no check span: %+v", spans)
		}
		p.text("tick")
		spans = ownSpans(t, dir)
	}
	parentIs(t, spans, "tick", "command")
	parentIs(t, spans, "act.launch", "tick")
	parentIs(t, spans, "run.launch", "act.launch")
	parentIs(t, spans, "act.run_check", "tick")
	m := byID(spans)
	for _, s := range byName(spans, "check") { // the start of the check, or the wait for it
		if p := m[s.Parent].Name; p != "act.run_check" && p != "act.wait_check" {
			t.Errorf("check %d has parent %q", s.ID, p)
		}
	}
	for _, name := range []string{"lock.wait.project", "lock.held.project", "store.above.list"} {
		got := byName(spans, name)
		if len(got) == 0 {
			t.Errorf("no %s span", name)
		}
		for _, s := range got {
			if !underAny(m, s, byName(spans, "command")) {
				t.Errorf("%s (id %d) is not under a command span", name, s.ID)
			}
		}
	}
	for _, s := range byName(spans, "run.settle") {
		if !hasAny(spans, s.ID) {
			t.Errorf("run.settle %d has no child: its store writes are elsewhere", s.ID)
		}
	}
	for _, cmd := range byName(spans, "command") {
		if got := coverage(spans, cmd.ID); got < 0.9 {
			t.Errorf("children of command %d cover %.0f%% of it, want 90%%", cmd.ID, 100*got)
		}
	}
}

func underAny(m map[uint64]span, s span, roots []span) bool {
	return slices.ContainsFunc(roots, func(r span) bool { return under(m, s, r.ID) })
}

func hasAny(spans []span, id uint64) bool {
	return slices.ContainsFunc(spans, func(s span) bool { return s.Parent == id })
}

func hasChild(spans []span, id uint64, name string) bool {
	for _, s := range spans {
		if s.Parent == id && s.Name == name {
			return true
		}
	}
	return false
}

func TestTraceTickNeverRecordsText(t *testing.T) {
	board := "workspace = \".berimbau/numbat-hook\"\n[[step]]\nid = \"plan\"\nagents = [{ name = \"wombat-agent\" }]\nexit = [{ check = \"quokka-check\" }]\n"
	p := newProject(t, board, map[string]string{"agents/wombat-agent": "true", "checks/quokka-check": "true",
		"numbat-hook": `case $1 in
prepare) mkdir -p "$PWD/../wt-echidna-branch"; cd "$PWD/../wt-echidna-branch"; git init -q -b echidna-branch . >&2; pwd ;;
esac`})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "zebra-title")
	dir := traceFresh(t)
	var spans []span
	for end := time.Now().Add(30 * time.Second); len(byName(spans, "check")) == 0 && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		p.text("tick")
		spans = ownSpans(t, dir)
	}
	for _, f := range traceFiles(t, dir) {
		for _, s := range f {
			if !slices.Contains(spantrace.Names, spantrace.Name(s.Name)) {
				t.Errorf("name %q is not a constant", s.Name)
			}
			for a := range s.Attrs {
				if !slices.Contains(spantrace.Attrs, spantrace.Attr(a)) {
					t.Errorf("attribute %q is not a constant", a)
				}
			}
		}
	}
	if len(byName(spans, "hook")) == 0 {
		t.Error("no hook span: the test would not see a hook's text")
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	for _, path := range paths {
		b, _ := os.ReadFile(path)
		for _, text := range []string{"wombat-agent", "quokka-check", "zebra-title", "numbat-hook", "echidna-branch", c.ID, p.root, "workspace.lock", ".lock", "main"} {
			if strings.Contains(string(b), text) {
				t.Errorf("%s holds %q", filepath.Base(path), text)
			}
		}
	}
}

func TestTraceIdleTickCoverage(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	dir := traceFresh(t)
	if _, e, code := p.run("tick"); code != 0 {
		t.Fatalf("tick: %d %s", code, e)
	}
	spans, _ := traceOf(t, dir)
	parentIs(t, spans, "tick", "command")
	cmd := byName(spans, "command")[0]
	if got := coverage(spans, cmd.ID); got < 0.9 {
		t.Errorf("children of command cover %.0f%% of it, want 90%%", 100*got)
	}
}

func TestTraceWatchRootsPerTick(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	dir := traceFresh(t)
	passes := 0
	var flushed []span
	restore := cli.SetPause(func(ctx context.Context, _ time.Duration) {
		passes++
		if passes == 3 {
			flushed, _ = traceOf(t, dir) // before the command ends: the ticks are on disk
			panicStop(ctx)
		}
	})
	defer restore()
	p.run("tick", "--watch", "--forever")
	// An idle watch polls after its first tick: a pass is a tick or a poll.
	if n := len(byName(flushed, "tick")) + len(byName(flushed, "poll")); n < 3 {
		t.Errorf("%d tick and poll spans on disk before the end, want 3", n)
	}
	spans, _ := traceOf(t, dir)
	if len(byName(spans, "tick")) == 0 {
		t.Error("no tick span")
	}
	for _, s := range append(byName(spans, "tick"), byName(spans, "poll")...) {
		if s.Parent != 0 {
			t.Errorf("%s %d has parent %d, want a root", s.Name, s.ID, s.Parent)
		}
	}
	if len(byName(spans, "sleep")) < 3 {
		t.Errorf("sleep spans: %d", len(byName(spans, "sleep")))
	}
	cmd := byName(spans, "command")[0]
	if hasChild(spans, cmd.ID, "tick") {
		t.Error("a tick is under the command of a watch")
	}
}

func TestTraceServeRootsPerTick(t *testing.T) {
	dir := traceFresh(t)
	reg := &boards.Registry{Boards: []boards.Board{{Path: "/a"}, {Path: "/b"}}}
	ctx, sp := spantrace.Start(context.Background(), spantrace.Command)
	code := cli.ServeLoop(spantrace.Detach(ctx), time.Second, true,
		func() (*boards.Registry, error) { return reg, nil },
		func(boards.Board) error { return nil },
		func(context.Context, time.Duration) {}, io.Discard)
	sp.End()
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	spans, _ := traceOf(t, dir)
	ticks := byName(spans, "tick")
	if len(ticks) != 2 {
		t.Fatalf("%d tick spans, want one per board", len(ticks))
	}
	for _, s := range ticks {
		if s.Parent != 0 {
			t.Errorf("tick %d has parent %d, want a root", s.ID, s.Parent)
		}
	}
}

func TestTraceMoreTicksThanCap(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	dir := traceFresh(t)
	restore := spantrace.SetSpanCapForTest(20)
	defer restore()
	for i := 0; i < 12; i++ {
		p.run("tick")
	}
	spantrace.Flush()
	files := traceFiles(t, dir)
	if len(files) < 2 {
		t.Fatalf("%d files, want a roll", len(files))
	}
	ids := map[uint64]bool{}
	for _, f := range files {
		if len(f) > 20 {
			t.Errorf("a file has %d spans, cap 20", len(f))
		}
		for _, s := range f {
			ids[s.ID] = true
		}
	}
	var max uint64
	for id := range ids {
		max = max2(max, id)
	}
	if uint64(len(ids)) != max {
		t.Errorf("%d distinct spans, ids go to %d: some were lost", len(ids), max)
	}
	if !strings.Contains(strings.Join(names(files), " "), "command") {
		t.Error("no command span")
	}
}

// ownSpans is the spans of this process: the file that holds its ticks. The supervisors of
// the agents and checks it starts are berimbau processes too, and write files of their own.
func ownSpans(t *testing.T, dir string) []span {
	t.Helper()
	for _, f := range traceFiles(t, dir) {
		if len(byName(f, "tick")) > 0 {
			return f
		}
	}
	return nil
}

// panicStop sends this process the SIGTERM a watch stops on and waits for it to land.
func panicStop(ctx context.Context) {
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	<-ctx.Done()
}

// traceFiles flushes and reads every trace file of dir, one slice of spans each.
func traceFiles(t *testing.T, dir string) [][]span {
	t.Helper()
	spantrace.Flush()
	paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	var out [][]span
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(string(b), "\n") {
			t.Errorf("%s does not end in a newline", p)
		}
		var f []span
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var s span
			if err := json.Unmarshal([]byte(l), &s); err != nil {
				t.Fatalf("%s: line %q: %v", p, l, err)
			}
			f = append(f, s)
		}
		out = append(out, f)
	}
	return out
}

func max2(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func names(files [][]span) []string {
	var out []string
	for _, f := range files {
		for _, s := range f {
			out = append(out, s.Name)
		}
	}
	return out
}

package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/cli"
	"berimbau/internal/spantrace"
)

type span struct {
	Name   string           `json:"name"`
	ID     uint64           `json:"id"`
	Parent uint64           `json:"parent"`
	Start  int64            `json:"start"`
	Dur    int64            `json:"dur"`
	Attrs  map[string]int64 `json:"attrs"`
}

// traceFresh makes the next command look like a new process: no kept store, a new trace
// directory. It returns the directory.
func traceFresh(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "trace")
	t.Setenv("BERIMBAU_TRACE", dir)
	spantrace.Reset()
	t.Cleanup(spantrace.Reset)
	cli.ForgetKept()
	return dir
}

// traceOf flushes and reads the one trace file of dir.
func traceOf(t *testing.T, dir string) ([]span, []byte) {
	t.Helper()
	spantrace.Flush()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("trace files = %v, want one", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var out []span
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var s span
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		out = append(out, s)
	}
	return out, b
}

func countSpans(spans []span, name string) int {
	n := 0
	for _, s := range spans {
		if s.Name == name {
			n++
		}
	}
	return n
}

// withCards is a project with n cards, and the ids.
func withCards(t *testing.T, n int, title string) (*project, []string) {
	t.Helper()
	p := newProject(t, plainSteps, nil)
	p.ok(&struct{}{}, "update", "--yes")
	var ids []string
	for i := 0; i < n; i++ {
		var c card
		p.ok(&c, "add", title)
		ids = append(ids, c.ID)
	}
	return p, ids
}

func TestTraceCardNoBackendList(t *testing.T) {
	p, ids := withCards(t, 3, "plain title")
	dir := traceFresh(t)
	if _, e, code := p.run("card", ids[0]); code != 0 {
		t.Fatalf("card: %d %s", code, e)
	}
	spans, _ := traceOf(t, dir)
	if n := countSpans(spans, "store.below.list"); n != 0 {
		t.Errorf("card made %d backend Lists, want 0: %+v", n, spans)
	}
	if countSpans(spans, "command") != 1 {
		t.Errorf("spans = %+v", spans)
	}
}

func TestTraceStatusOneBackendList(t *testing.T) {
	p, _ := withCards(t, 3, "plain title")
	dir := traceFresh(t)
	if _, e, code := p.run("status"); code != 0 {
		t.Fatalf("status: %d %s", code, e)
	}
	spans, _ := traceOf(t, dir)
	if n := countSpans(spans, "store.below.list"); n != 1 {
		t.Errorf("status made %d backend Lists, want 1: %+v", n, spans)
	}
}

func TestTraceChildrenOfCommand(t *testing.T) {
	p, _ := withCards(t, 3, "plain title")
	dir := traceFresh(t)
	p.run("status")
	spans, _ := traceOf(t, dir)
	byID := map[uint64]span{}
	var command uint64
	for _, s := range spans {
		byID[s.ID] = s
		if s.Name == "command" {
			command = s.ID
		}
	}
	under := func(s span) bool {
		for i := 0; i < 20 && s.Parent != 0; i++ {
			if s.Parent == command {
				return true
			}
			s = byID[s.Parent]
		}
		return false
	}
	for _, name := range []string{"log.list", "log.cards", "fold", "store.above.list", "store.below.list"} {
		found := false
		for _, s := range spans {
			if s.Name == name {
				found = true
				if !under(s) {
					t.Errorf("%s (id %d) is not under the command span", name, s.ID)
				}
			}
		}
		if !found {
			t.Errorf("no %s span in %+v", name, spans)
		}
	}
	var pages int64
	for _, s := range spans {
		pages += s.Attrs["pages"]
	}
	if pages == 0 {
		t.Errorf("no page reads counted: %+v", spans)
	}
}

// TestTraceOwnCommandsHaveOneRoot: the commands that open no engine of their own run
// their work under the command span too.
func TestTraceOwnCommandsHaveOneRoot(t *testing.T) {
	b := two(t)[1]
	for _, args := range [][]string{{"stats"}, {"lessons"}, {"flow", "--json"}, {"boards"}} {
		t.Run(args[0], func(t *testing.T) {
			dir := traceFresh(t)
			b.ok(args...)
			spans, _ := traceOf(t, dir)
			if len(spans) < 2 {
				t.Fatalf("only %+v: the command recorded no work", spans)
			}
			for _, s := range spans {
				if s.Parent == 0 && s.Name != "command" {
					t.Errorf("%s is a root, not under the command", s.Name)
				}
			}
		})
	}
}

func TestTraceStatusUnder10KB(t *testing.T) {
	p, _ := withCards(t, 200, "plain title")
	dir := traceFresh(t)
	if _, e, code := p.run("status"); code != 0 {
		t.Fatalf("status: %d %s", code, e)
	}
	_, b := traceOf(t, dir)
	if len(b) >= 10<<10 {
		t.Errorf("trace is %d bytes, want under 10240", len(b))
	}
}

func TestTraceNeverRecordsText(t *testing.T) {
	const title = "zebra-title-quokka"
	p, ids := withCards(t, 2, title)
	dir := traceFresh(t)
	p.run("status")
	p.run("card", ids[0])
	p.run("add", "secret-prompt-wombat")
	_, b := traceOf(t, dir)
	for _, text := range []string{title, "secret-prompt-wombat", p.root, ids[0], ids[1], "cards/", ".berimbau"} {
		if strings.Contains(string(b), text) {
			t.Errorf("the trace holds %q", text)
		}
	}
	// What a trace can hold is the listed names and attributes.
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var s span
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatal(err)
		}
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

func TestTraceOffSameOutput(t *testing.T) {
	p, _ := withCards(t, 3, "plain title")
	t.Setenv("BERIMBAU_TRACE", "")
	spantrace.Reset()
	cli.ForgetKept()
	off, _, _ := p.run("status", "--json")
	dir := traceFresh(t)
	on, _, _ := p.run("status", "--json")
	if off != on || off == "" {
		t.Errorf("status differs:\noff: %s\non:  %s", off, on)
	}
	if spans, _ := traceOf(t, dir); len(spans) == 0 {
		t.Error("nothing recorded")
	}
}

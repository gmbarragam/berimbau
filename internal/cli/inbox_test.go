package cli_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"berimbau/internal/cli"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
	"berimbau/internal/state"
)

// typed hands the session one chunk per read, as a terminal does, so a lone ESC stays
// lone. A func() step runs between two reads.
type typed struct{ steps []any }

func keys(steps ...any) *typed { return &typed{steps} }

func (k *typed) Read(p []byte) (int, error) {
	for len(k.steps) > 0 {
		step := k.steps[0]
		k.steps = k.steps[1:]
		switch s := step.(type) {
		case func():
			s()
		case string:
			return copy(p, s), nil
		}
	}
	return 0, io.EOF
}

// inbox runs a session on the typed keys and returns every screen it drew.
func (p *project) inbox(steps ...any) string {
	p.t.Helper()
	var out, errb bytes.Buffer
	code := cli.InboxSession(keys(steps...), &out, &errb, 200, 40, func(string) flow.Repo { return p.fake })
	if code != 0 || errb.Len() > 0 {
		p.t.Fatalf("inbox -i: exit %d\nstderr %s\nscreens %s", code, errb.String(), out.String())
	}
	return out.String()
}

// screens splits a session's output at each clear.
func screens(out string) []string { return strings.Split(out, "\x1b[H\x1b[2J")[1:] }

func lastScreen(out string) string {
	s := screens(out)
	return s[len(s)-1]
}

func (p *project) card(id string) card {
	p.t.Helper()
	var c card
	p.ok(&c, "card", id)
	return c
}

func (p *project) tickUntil(id, status string) {
	p.t.Helper()
	for end := time.Now().Add(20 * time.Second); p.card(id).Status != status; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("card never got %s: %+v", status, p.card(id))
		}
		p.run("tick")
	}
}

func count(c card, kind string) int {
	return len(slices.DeleteFunc(c.kinds(), func(k string) bool { return k != kind }))
}

const (
	gateOnly = "[[step]]\nid = \"review\"\ngate = \"human\"\nowner = \"github:ana\"\n"
	asking   = "[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\n"
)

var askScript = map[string]string{"agents/ask": `printf '%s' '{"text":{"summary":"which database?\u001b[2J"}}' > "$BERIMBAU_RUN_DIR/meta.json"
exit 76`}

// parked is a project with one card taken here and ticked until it waits for a person.
func parked(t *testing.T, board string, scripts map[string]string) (*project, string) {
	t.Helper()
	p := newProject(t, board, scripts)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "gated work")
	p.tickUntil(c.ID, "awaiting_human")
	return p, c.ID
}

// The engine refuses every write to a newer card, so none is offered; its PR still opens.
func TestInboxOffersNoWriteOnANewerCard(t *testing.T) {
	v := engine.View{Card: state.Card{Status: state.Running, Owner: "github:ana", NewerEvent: "x"}}
	if got := cli.Actions("blocked", v, "", "github:ana", true); got != "" {
		t.Errorf("actions = %q, want none", got)
	}
	if got := cli.Actions("blocked", v, "/some/dir", "github:ana", true); got != "o" {
		t.Errorf("actions with a workspace = %q, want o", got)
	}
}

func TestInboxActionsByKind(t *testing.T) {
	view := func(status state.Status, owner string) engine.View {
		return engine.View{Card: state.Card{Status: status, Owner: owner}}
	}
	const me = "github:ana"
	for _, tc := range []struct {
		kind    string
		status  state.Status
		owner   string
		boardOK bool
		want    string
	}{
		{"gate", state.AwaitingHuman, me, true, "ars"},
		{"gate", state.AwaitingHuman, "", true, "ars"},
		{"gate", state.AwaitingHuman, me, false, "as"},
		{"gate", state.AwaitingHuman, "github:bob", true, "s"},
		{"held", state.AwaitingHuman, me, true, "rs"},
		{"held", state.AwaitingHuman, me, false, "s"},
		{"held", state.AwaitingHuman, "github:bob", true, "s"},
		{"failed", state.Failed, me, true, ""},
		{"stopped", state.Stopped, me, true, "t"},
		{"needs_take", state.Idle, "", true, "ts"},
		{"needs_take", state.Done, "", true, ""},
		{"assigned", state.Idle, me, true, "ts"},
		{"assigned", state.Failed, me, true, "t"},
		{"assigned", state.Done, me, true, ""},
		{"blocked", state.Idle, me, true, "s"},
		{"blocked", state.AwaitingHuman, me, true, "s"},
	} {
		v := view(tc.status, tc.owner)
		if got := cli.Actions(tc.kind, v, "", me, tc.boardOK); got != tc.want {
			t.Errorf("%s, %s, owner %q, board %v: %q, want %q", tc.kind, tc.status, tc.owner, tc.boardOK, got, tc.want)
		}
		if got := cli.Actions(tc.kind, v, "/some/dir", me, tc.boardOK); got != tc.want+"o" {
			t.Errorf("%s with a workspace: %q, want %q", tc.kind, got, tc.want+"o")
		}
	}
}

func TestInboxKeys(t *testing.T) {
	got := cli.Keys(keys("j", "k", "\x1b[A", "\x1b[B", "\x1bOA", "\x1b", "\r", "\x1b[3~", "\x1b[1;5A", "\x1bx", "q"))
	want := []string{"j", "k", "up", "down", "up", "esc", "enter", "ignore", "ignore", "ignore", "q"}
	if !slices.Equal(got, want) {
		t.Fatalf("keys = %q, want %q", got, want)
	}
}

func TestInboxApproveGate(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	out := p.inbox("a", "y", "q")
	s := screens(out)
	if !strings.Contains(s[0], "> gate  gated work  review  gate") || !strings.Contains(s[0], "a approve · r back · s stop ·") {
		t.Fatalf("list:\n%s", s[0])
	}
	if !strings.Contains(s[1], `approve "gated work" at step review? [y/N]`) {
		t.Fatalf("confirm:\n%s", s[1])
	}
	last := lastScreen(out)
	if !strings.Contains(last, id+"  review  ") || !strings.Contains(last, "nothing waits for you") {
		t.Fatalf("after approve:\n%s", last)
	}
	if c := p.card(id); count(c, "approved") != 1 {
		t.Fatalf("events %v", c.kinds())
	}
}

func TestInboxApproveDeclined(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	before := p.pages()
	p.inbox("a", "n", "q")
	p.inbox("s", "n", "q")
	if p.pages() != before {
		t.Fatalf("declining wrote: %v", p.card(id).kinds())
	}
}

func TestInboxRejectMultiline(t *testing.T) {
	p, id := parked(t, asking, askScript)
	p.inbox("r", "use postgres\rnão sqliteé", "\x7f", "\x04", "q")
	var view struct {
		Events []struct {
			Kind string
			Text map[string]string
		}
	}
	p.ok(&view, "card", id)
	var reasons []string
	for _, e := range view.Events {
		if e.Kind == "rejected" {
			reasons = append(reasons, e.Text["reason"])
		}
	}
	if len(reasons) != 1 || reasons[0] != "use postgres\nnão sqlite" || !utf8.ValidString(reasons[0]) {
		t.Fatalf("rejected reasons %q", reasons)
	}
}

func TestInboxRejectBlankAndCancel(t *testing.T) {
	p, id := parked(t, asking, askScript)
	before := p.pages()
	if out := p.inbox("r", " \r", "\x04", "q"); !strings.Contains(lastScreen(out), "a reason is required") {
		t.Fatalf("blank:\n%s", lastScreen(out))
	}
	if out := p.inbox("r", "never sent", "\x1b", "q"); !strings.Contains(lastScreen(out), "back cancelled") {
		t.Fatalf("cancel:\n%s", lastScreen(out))
	}
	if p.pages() != before {
		t.Fatalf("wrote: %v", p.card(id).kinds())
	}
}

func TestInboxTakeAndStop(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "untaken")
	p.inbox("t", "q")
	if got := p.card(c.ID); count(got, "taken") != 1 {
		t.Fatalf("t on needs_take: %v", got.kinds())
	}
	p.tickUntil(c.ID, "awaiting_human")
	out := p.inbox("s", "y", "q")
	if got := p.card(c.ID); got.Status != "stopped" || !strings.Contains(lastScreen(out), "> stopped") {
		t.Fatalf("s y: %v\n%s", got.kinds(), lastScreen(out))
	}
	p.inbox("t", "q")
	if got := p.card(c.ID); got.Status == "stopped" || count(got, "taken") != 2 {
		t.Fatalf("t on stopped: %s %v", got.Status, got.kinds())
	}
}

func TestInboxInvalidKey(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	p.run("add", "--no-take", "untaken")
	before := p.pages()
	if out := p.inbox("a", "q"); !strings.Contains(lastScreen(out), "a is not available here") || p.pages() != before {
		t.Fatalf("%d new pages\n%s", p.pages()-before, lastScreen(out))
	}
}

func TestInboxStaleRow(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	// The gate is passed again by the time y is typed: only the head says so.
	out := p.inbox(func() { p.run("stop", id); p.run("take", id); p.tickUntil(id, "awaiting_human") }, "a", "y", "q")
	if c := p.card(id); count(c, "approved") != 0 {
		t.Fatalf("a stale row approved: %v", c.kinds())
	}
	if !strings.Contains(lastScreen(out), "card "+id+" changed since it was listed") {
		t.Fatalf("%s", lastScreen(out))
	}
}

func TestInboxEngineRefusalKeepsSession(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	out := p.inbox("r", "no", "\x04", "\r", "q")
	s := screens(out)
	if refused := s[len(s)-2]; !strings.Contains(refused, "berimbau back: step review has no agent to redo the work") {
		t.Fatalf("refusal:\n%s", refused)
	}
	if !strings.Contains(lastScreen(out), "events:") || count(p.card(id), "rejected") != 0 {
		t.Fatalf("enter after the refusal:\n%s", lastScreen(out))
	}
}

func TestInboxEmptyAndEOF(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	for _, steps := range [][]any{nil, {"j", "k", "\r", "a", "q"}, {"\x1b"}, {"\x03"}} {
		if out := p.inbox(steps...); !strings.Contains(lastScreen(out), "nothing waits for you") {
			t.Fatalf("%q:\n%s", steps, out)
		}
	}
}

func TestInboxScrollsAndCuts(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	for _, title := range []string{"oldest", "middle", "newest " + strings.Repeat("x", 80)} {
		p.run("add", "--no-take", title)
	}
	var out, errb bytes.Buffer
	cli.InboxSession(keys("j", "j", "j"), &out, &errb, 30, 5, func(string) flow.Repo { return p.fake })
	last := lastScreen(out.String())
	if !strings.Contains(last, "> needs_take  oldest") || strings.Contains(last, "newest") {
		t.Fatalf("the list did not scroll to the selection:\n%s", last)
	}
	for _, line := range strings.Split(strings.TrimRight(screens(out.String())[0], "\n"), "\n") {
		if utf8.RuneCountInString(line) > 30 {
			t.Errorf("line wider than 30: %q", line)
		}
	}
}

func TestInboxDetail(t *testing.T) {
	p, _ := parked(t, asking, askScript)
	out := p.inbox("\r", "\x1b", "q")
	s := screens(out)
	for _, want := range []string{"events:", "held: which database?[2J", "last run: which database?[2J", "r back · s stop · esc back"} {
		if !strings.Contains(s[1], want) {
			t.Errorf("detail misses %q:\n%s", want, s[1])
		}
	}
	if strings.Contains(s[1], "\x1b") || strings.Contains(s[1], "PR:") {
		t.Errorf("detail has an escape or a PR:\n%q", s[1])
	}
	if !strings.Contains(s[0], "agent_needs_human  which database?") || !strings.Contains(s[2], "> held") {
		t.Errorf("list:\n%s\nafter esc:\n%s", s[0], s[2])
	}
}

func TestInboxPR(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	bin, work, calls := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "calls")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	fake := func(body string) {
		write(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho \"$(pwd -P) $*\" >> "+calls+"\n"+body+"\n", 0o755)
	}
	called := func() string {
		b, _ := os.ReadFile(calls)
		os.Remove(calls)
		return string(b)
	}

	fake("echo https://example.test/pr/7")
	if out := p.inbox("\r", "o", "q"); called() != "" || strings.Contains(out, "o PR ·") || !strings.Contains(out, "o is not available here") {
		t.Fatalf("without a workspace:\n%s", out)
	}

	write(t, filepath.Join(p.root, ".berimbau", "runs", id, "workspace"), work+"\n", 0o644)
	out := p.inbox("\r", "o", "q")
	real, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	want := real + " pr view --json url --jq .url\n" + real + " pr view --web\n"
	if got := called(); got != want || !strings.Contains(screens(out)[1], "PR: https://example.test/pr/7") {
		t.Fatalf("gh calls %q, want %q\n%s", got, want, out)
	}

	fake("echo 'no pull requests found' >&2\nexit 1")
	out = p.inbox("\r", "o", "q")
	if strings.Contains(out, "PR:") || !strings.Contains(screens(out)[1], "no PR link: no pull requests found") ||
		strings.Contains(screens(out)[1], "o PR ·") || !strings.Contains(lastScreen(out), "o is not available here") {
		t.Fatalf("a failing gh:\n%s", out)
	}
	if got := called(); strings.Count(got, "\n") != 1 {
		t.Fatalf("a failed lookup is cached: %q", got)
	}

	if err := os.Remove(work); err != nil {
		t.Fatal(err)
	}
	if out := p.inbox("o", "q"); called() != "" || !strings.Contains(out, "o is not available here") {
		t.Fatalf("a workspace that is gone:\n%s", out)
	}
}

package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

const pausedSays = "paused: no new runs start here; inside the project: berimbau boards resume .\n"

// agentBoard is an active board of one step, whose agent runs script, with one card taken
// here. The config of the test is shared by the boards made after the first.
func agentBoard(t *testing.T, r *repo, script string) (*repo, string) {
	t.Helper()
	r.put(".berimbau/board.toml", "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\ngate = \"human\"\n")
	r.put(".berimbau/agents/ok", "#!/bin/sh\n"+script+"\n")
	r.put(".gitignore", ".berimbau/runs/\n.berimbau/store/\n")
	r.publish()
	r.ok("add", "card")
	return r, firstCard(t, r)
}

type cardNow struct {
	Status string
	Events []struct{ Kind string }
}

func cardOf(t *testing.T, r *repo, id string) cardNow {
	t.Helper()
	t.Chdir(r.root)
	var c cardNow
	if err := json.Unmarshal([]byte(r.ok("card", id, "--json")), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c cardNow) count(kind string) (n int) {
	for _, e := range c.Events {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// passUntil runs serve passes until the card has status.
func passUntil(t *testing.T, r *repo, id, status string) cardNow {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, errOut, code := serve("--once"); code != 0 {
			t.Fatalf("serve --once: exit %d\n%s", code, errOut)
		}
		if c := cardOf(t, r, id); c.Status == status {
			return c
		} else if time.Now().After(end) {
			t.Fatalf("card never got %s: %+v", status, c)
		}
	}
}

func boardsFile(t *testing.T) string {
	t.Helper()
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func twoAgentBoards(t *testing.T) (a, b *repo, aCard, bCard string) {
	t.Helper()
	first := newRepo(t)
	first.ok("init", "--runner", "none")
	a, aCard = agentBoard(t, first, "true")
	second := another(t)
	second.ok("init", "--runner", "none")
	b, bCard = agentBoard(t, second, "true")
	return a, b, aCard, bCard
}

// A test's temporary directories are removed only after what its boards launched has ended:
// a supervisor still writing into one fails the removal.
func TestRepoWaitsForWhatItLaunched(t *testing.T) {
	if !isolate(t) {
		return
	}
	dir := t.TempDir()
	for name, repoOf := range map[string]func(*testing.T) *repo{"newRepo": newRepo, "another": another} {
		done := filepath.Join(dir, name)
		t.Run(name, func(t *testing.T) {
			if name == "another" {
				newRepo(t) // the config another() shares
			}
			r := repoOf(t)
			r.ok("init", "--runner", "none")
			// The agent must outlive the test body, which leaves no event to wait on:
			// waiting for the body to end is what is under test.
			agentBoard(t, r, "sleep 1; : > '"+done+"'")
			serve("--once")
		})
		if _, err := os.Stat(done); err != nil {
			t.Errorf("%s: the test ended before its agent did: %v", name, err)
		}
	}
}

func TestPausedBoardLaunchesNothingOnServePass(t *testing.T) {
	a, b, aCard, bCard := twoAgentBoards(t)
	a.ok("boards", "pause", a.root)
	passUntil(t, b, bCard, "awaiting_human")
	if c := cardOf(t, a, aCard); c.count("claimed") != 0 || c.Status != "idle" {
		t.Fatalf("the paused board launched: %+v", c)
	}
	// tick, inside the paused project, is the same.
	a.ok("tick")
	if c := cardOf(t, a, aCard); c.count("claimed") != 0 {
		t.Fatalf("tick launched in the paused board: %+v", c)
	}
}

func TestResumeLaunchesAgain(t *testing.T) {
	a, _, aCard, _ := twoAgentBoards(t)
	a.ok("boards", "pause", a.root)
	serve("--once")
	if out := a.ok("boards", "resume", filepath.Base(a.root)); out != "resumed "+filepath.Base(a.root)+"\n" {
		t.Fatalf("resume said %q", out)
	}
	if strings.Contains(boardsFile(t), "paused") {
		t.Fatalf("a resumed file keeps the key:\n%s", boardsFile(t))
	}
	if c := passUntil(t, a, aCard, "awaiting_human"); c.count("claimed") != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestRunGoingAtPauseFinishes(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	release := filepath.Join(t.TempDir(), "go")
	_, id := agentBoard(t, r, "while [ ! -f '"+release+"' ]; do sleep 0.1; done")
	// Lets the agent end even when the test fails.
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	passUntil(t, r, id, "running")
	r.ok("boards", "pause", ".")
	write(t, release, "", 0o644)
	if c := passUntil(t, r, id, "awaiting_human"); c.count("run_ended") != 1 || c.count("claimed") != 1 {
		t.Fatalf("the run going at the pause was not recorded to its end: %+v", c)
	}
}

func TestPauseTwiceEqualsOnce(t *testing.T) {
	r := activeBoard(t)
	name := filepath.Base(r.root)
	before := r.ok("status", "--json")
	if out := r.ok("boards", "pause", "."); out != "paused "+name+"\n" {
		t.Fatalf("pause said %q", out)
	}
	file := boardsFile(t)
	if out := r.ok("boards", "pause", name); out != name+" is already paused\n" || boardsFile(t) != file {
		t.Fatalf("pause again said %q, file:\n%s", out, boardsFile(t))
	}
	var v struct {
		Name, Path string
		Paused     bool
	}
	if err := json.Unmarshal([]byte(r.ok("boards", "pause", ".", "--json")), &v); err != nil || !v.Paused || v.Name != name || v.Path != r.root {
		t.Fatalf("%+v %v", v, err)
	}
	r.ok("boards", "resume", ".")
	if out := r.ok("boards", "resume", "."); out != name+" is not paused\n" {
		t.Fatalf("resume again said %q", out)
	}
	// Neither wrote an event or touched the project.
	if after := r.ok("status", "--json"); after != before {
		t.Fatalf("status changed:\n%s\n%s", before, after)
	}
	if out := r.git("status", "--porcelain", ".berimbau/board.toml"); out != "" {
		t.Fatalf("the board changed: %s", out)
	}
}

type listed struct {
	Boards []map[string]any
}

func listBoards(t *testing.T, r *repo) listed {
	t.Helper()
	var l listed
	if err := json.Unmarshal([]byte(r.ok("boards", "--json")), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestBoardsListsMissing(t *testing.T) {
	r := activeBoard(t)
	gone := filepath.Join(t.TempDir(), "gone")
	register(t, boards.Board{Path: gone}, boards.Board{Path: r.root})
	out := r.ok("boards")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "gone "+gone+" missing" || !strings.Contains(lines[1], " active ") {
		t.Fatalf("boards:\n%s", out)
	}
	r.ok("boards", "pause", gone)
	l := listBoards(t, r)
	if g := l.Boards[0]; g["state"] != "missing" || g["paused"] != true || g["running"] != nil || g["wip"] != nil {
		t.Fatalf("missing and paused: %v", g)
	}
	if a := l.Boards[1]; a["state"] != "active" || a["paused"] != false || a["running"] != 0.0 {
		t.Fatalf("the other board: %v", a)
	}
	r.ok("boards", "resume", "gone")
	if g := listBoards(t, r).Boards[0]; g["paused"] != false {
		t.Fatalf("resumed: %v", g)
	}
}

func TestBoardsBrokenBoardDoesNotHideOthers(t *testing.T) {
	rs := two(t)
	write(t, filepath.Join(rs[0].root, ".berimbau", "board.toml"), "not toml [", 0o644)
	out, _, code := rs[1].run("boards")
	if code != 1 || !strings.Contains(out, "error: ") || !strings.Contains(out, "0 running") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestBoardsCountsAndWIP(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	release := filepath.Join(t.TempDir(), "go")
	_, first := agentBoard(t, r, "while [ ! -f '"+release+"' ]; do sleep 0.1; done")
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	r.ok("add", "gated")
	// The first card runs and holds the wip; the second is moved past it to the gate.
	passUntil(t, r, first, "running")
	var st struct {
		Cards []struct{ ID, Title string }
	}
	if err := json.Unmarshal([]byte(r.ok("status", "--json")), &st); err != nil || len(st.Cards) != 2 {
		t.Fatal(st, err)
	}
	r.put(".berimbau/board.toml", "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\ngate = \"human\"\nnext = \"review\"\n\n"+
		"[[step]]\nid = \"review\"\ngate = \"human\"\n")
	r.publish()
	r.ok("move", st.Cards[1].ID, "review")
	r.ok("take", st.Cards[1].ID)
	r.ok("tick")
	got := listBoards(t, r).Boards[0]
	if got["running"] != 1.0 || got["waiting"] != 1.0 || got["used"] != 1.0 || got["wip"] != 1.0 {
		t.Errorf("%v", got)
	}
	if out := r.ok("boards"); !strings.Contains(out, "active  1 running  1 waiting for you  wip 1/1\n") {
		t.Errorf("boards:\n%s", out)
	}
	write(t, release, "", 0o644)
	passUntil(t, r, first, "awaiting_human")
}

func TestStatusAndInboxSayPaused(t *testing.T) {
	r := activeBoard(t)
	r.ok("add", "--no-take", "a card")
	name := filepath.Base(r.root)
	commands := [][]string{{"status"}, {"status", "--all"}, {"inbox"}, {"inbox", "--all"}}
	for _, args := range commands {
		if out := r.ok(args...); strings.Contains(out, "paused") {
			t.Errorf("active, %v:\n%s", args, out)
		}
		if out := r.ok(append(args, "--json")...); strings.Contains(out, `"paused"`) {
			t.Errorf("active, %v --json has the key:\n%s", args, out)
		}
	}
	r.ok("boards", "pause", ".")
	for _, args := range commands {
		if out := r.ok(args...); !strings.Contains(out, pausedSays) {
			t.Errorf("paused, %v:\n%s", args, out)
		}
		if out := r.ok(append(args, "--json")...); !strings.Contains(out, `"paused": true`) {
			t.Errorf("paused, %v --json:\n%s", args, out)
		}
	}
	if out := r.ok("status"); !strings.HasPrefix(out, name+" · paused · 1 queued") {
		t.Errorf("summary:\n%s", out)
	}
	if out := r.ok("inbox"); !strings.Contains(out, "needs_take") {
		t.Errorf("the paused inbox lost its items:\n%s", out)
	}
}

// The session clears the screen before it draws, so the line has to be on the screen.
func TestInboxSessionSaysPaused(t *testing.T) {
	r := activeBoard(t)
	r.ok("add", "--no-take", "a card")
	inbox := func(steps ...any) string {
		var out, errb bytes.Buffer
		if code := cli.InboxSession(keys(steps...), &out, &errb, 200, 40, gitrepo.New); code != 0 {
			t.Fatalf("inbox -i: exit %d: %s", code, errb.String())
		}
		return out.String()
	}
	if out := inbox("q"); strings.Contains(out, pausedSays) {
		t.Errorf("active:\n%s", out)
	}
	r.ok("boards", "pause", ".")
	if out := inbox("j", "q"); !strings.HasPrefix(lastScreen(out), pausedSays) {
		t.Errorf("paused:\n%s", out)
	}
}

func TestBoardsPauseRefusedInsideAgent(t *testing.T) {
	r := activeBoard(t)
	file := boardsFile(t)
	t.Setenv("BERIMBAU_CONTRACT", "1")
	for _, sub := range []string{"pause", "resume"} {
		_, errOut, code := r.run("boards", sub, ".")
		if code != 1 || !strings.Contains(errOut, "people commands cannot run inside an agent or a check") {
			t.Errorf("%s: exit %d: %s", sub, code, errOut)
		}
	}
	if boardsFile(t) != file {
		t.Errorf("the file changed:\n%s", boardsFile(t))
	}
	if out := r.ok("boards"); !strings.Contains(out, r.root) {
		t.Errorf("boards:\n%s", out)
	}
}

func TestBoardsArgumentErrors(t *testing.T) {
	r := newRepo(t)
	if out := r.ok("boards"); out != "no boards registered (berimbau init registers one)\n" {
		t.Errorf("empty: %q", out)
	}
	if l := listBoards(t, r); l.Boards == nil || len(l.Boards) != 0 {
		t.Errorf("empty --json: %+v", l)
	}
	if err := os.MkdirAll(filepath.Join(r.root, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"pause"}, "usage: berimbau boards"},
		{[]string{"resume"}, "usage: berimbau boards"},
		{[]string{"nope"}, "usage: berimbau boards"},
		{[]string{"pause", "a", "b"}, "usage: berimbau boards"},
		{[]string{"pause", "nope"}, "no board \"nope\": run `berimbau boards`"},
		{[]string{"pause", ""}, "run `berimbau boards`"},
		{[]string{"pause", "."}, "is not a registered board"},
	} {
		_, errOut, code := r.run(append([]string{"boards"}, c.args...)...)
		if code != 1 || !strings.Contains(errOut, c.says) {
			t.Errorf("%q: exit %d: %s", c.args, code, errOut)
		}
	}
}

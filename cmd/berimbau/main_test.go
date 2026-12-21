package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/testenv"
)

// cli is the built binary, run from a directory below a temp project with
// PATH=/usr/bin:/bin plus the binary's own directory.
type cli struct {
	t          *testing.T
	bin, dir   string
	configPath string
}

var (
	buildOnce sync.Once
	buildDir  string // removed by TestMain
	buildBin  string
	buildErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if buildDir != "" {
		os.RemoveAll(buildDir)
	}
	testenv.RemoveState()
	os.Exit(code)
}

// build returns the binary, built once for the whole run: no test changes it, and a
// build per test cost more than most of the tests.
func build(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "berimbau-main-bin")
		if err != nil {
			buildErr = err
			return
		}
		buildDir, buildBin = dir, filepath.Join(dir, "berimbau")
		if out, err := exec.Command(gobin, "build", "-o", buildBin, ".").CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return buildBin
}

func newCLI(t *testing.T, bin, config string) *cli {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"plan\"\nnext = \"build\"\n\n[[step]]\nid = \"build\"\n")
	write(t, filepath.Join(root, "config.toml"), config)
	dir := filepath.Join(root, "src", "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &cli{t: t, bin: bin, dir: dir, configPath: filepath.Join(root, "config.toml")}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (c *cli) run(args ...string) (stdout, stderr string, code int) {
	c.t.Helper()
	cmd := exec.Command(c.bin, args...)
	cmd.Dir = c.dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin:" + filepath.Dir(c.bin),
		"HOME=" + c.t.TempDir(),
		"BERIMBAU_CONFIG=" + c.configPath,
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		c.t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

// ok runs a command with --json right after its name, requires success and decodes
// its output into v.
func (c *cli) ok(v any, args ...string) {
	c.t.Helper()
	out, errOut, code := c.run(slices.Insert(slices.Clone(args), 1, "--json")...)
	if code != 0 {
		c.t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		c.t.Fatalf("berimbau %v: %v\n%s", args, err, out)
	}
}

type card struct {
	ID, Title, Step, Status, Phase, Body string
	Warnings                             []string
	Events                               []struct {
		Kind  string
		Step  string
		Actor struct{ Kind, ID, Machine string }
		Text  map[string]string
	}
}

const config = "identity = \"github:ana\"\nmachine = \"laptop\"\n"

// publish commits the project and makes its board the active flow, which add needs.
func (c *cli) publish() {
	c.t.Helper()
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add .berimbau/board.toml && git commit -qm board")
	git.Dir = c.root()
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		c.t.Fatalf("git: %v\n%s", err, out)
	}
	c.ok(&struct{}{}, "update", "--yes")
}

func TestCLI(t *testing.T) {
	c := newCLI(t, build(t), config)

	c.publish()
	var created card
	c.ok(&created, "add", "--no-take", "fix the login\nsteps to reproduce")
	if created.Step != "plan" || created.Status != "idle" || created.Title != "fix the login" || len(created.ID) != 26 {
		t.Fatalf("new = %+v", created)
	}

	var status struct{ Cards []card }
	c.ok(&status, "status")
	if len(status.Cards) != 1 || status.Cards[0].ID != created.ID || status.Cards[0].Status != "idle" {
		t.Fatalf("status = %+v", status)
	}

	var moved card
	c.ok(&moved, "move", strings.ToUpper(created.ID[:16]), "build", "plan", "agreed")
	if moved.ID != created.ID || moved.Step != "build" || moved.Status != "idle" {
		t.Fatalf("move = %+v", moved)
	}

	var view card
	c.ok(&view, "card", created.ID)
	if view.Body != "steps to reproduce" || len(view.Events) != 2 || len(view.Warnings) != 0 {
		t.Fatalf("card = %+v", view)
	}
	m := view.Events[1]
	if m.Kind != "moved" || m.Step != "build" || m.Text["reason"] != "plan agreed" ||
		m.Actor.Kind != "human" || m.Actor.ID != "github:ana" || m.Actor.Machine != "laptop" {
		t.Fatalf("moved event = %+v", m)
	}

	if out, _, code := c.run("card", created.ID, "--json"); code != 0 || !json.Valid([]byte(out)) {
		t.Fatalf("--json after the card: exit %d\n%s", code, out)
	}

	var stopped, cancelled card
	c.ok(&stopped, "stop", created.ID)
	c.ok(&cancelled, "cancel", created.ID, "--", "--not-a-flag")
	if stopped.Status != "stopped" || cancelled.Status != "cancelled" || cancelled.Phase != "closed" {
		t.Fatalf("stop = %+v, cancel = %+v", stopped, cancelled)
	}
	c.ok(&view, "card", created.ID)
	var kinds []string
	for _, e := range view.Events {
		kinds = append(kinds, e.Kind)
	}
	if !slices.Equal(kinds, []string{"card_created", "moved", "stopped", "cancelled"}) || view.Events[3].Text["reason"] != "--not-a-flag" {
		t.Fatalf("events = %v, %+v", kinds, view.Events[3])
	}

	if _, errOut, code := c.run("move", created.ID, "plan"); code != 1 || !strings.Contains(errOut, "cancelled") {
		t.Fatalf("move on a cancelled card: exit %d, %q", code, errOut)
	}
	if _, errOut, code := c.run("move", created.ID, "ship"); code != 1 || !strings.Contains(errOut, `no step "ship"`) {
		t.Fatalf("move to an unknown step: exit %d, %q", code, errOut)
	}
	out, _, code := c.run("status")
	if code != 0 || strings.Contains(out, "fix the login") || !strings.HasSuffix(out, "1 cancelled hidden: berimbau status --closed\n") {
		t.Fatalf("status text: exit %d\n%s", code, out)
	}
	// --all reads the registered boards; this one is not until now.
	project := filepath.Dir(c.configPath)
	write(t, filepath.Join(project, "boards.toml"), fmt.Sprintf("[[board]]\npath = %q\n", project))
	out, _, code = c.run("status", "--all")
	if code != 0 || !strings.Contains(out, "\ncancelled\n  "+created.ID[:8]) || !strings.Contains(out, "fix the login") {
		t.Fatalf("status --all text: exit %d\n%s", code, out)
	}
}

func TestCLIExitCodes(t *testing.T) {
	bin := build(t)
	c := newCLI(t, bin, config)
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"bogus"}, 1, `unknown command "bogus"`},
		{[]string{"tick", "extra"}, 1, "usage: berimbau tick"},
		{[]string{"move", "only-a-card"}, 1, "usage: berimbau move <card> <step>"},
		{[]string{"status", "--bogus"}, 1, "flag provided but not defined"},
		{[]string{"card", "zzzz"}, 1, `no card "zzzz"`},
		{[]string{"__run", filepath.Join(t.TempDir(), "run")}, 1, "spec.json"},
		{[]string{"__run"}, 1, "usage: berimbau __run"},
	} {
		if _, errOut, code := c.run(tc.args...); code != tc.code || !strings.Contains(errOut, tc.want) {
			t.Errorf("berimbau %v: exit %d, stderr %q; want exit %d mentioning %q", tc.args, code, errOut, tc.code, tc.want)
		}
	}
	// No arguments and no terminal: every board's status.
	if out, errOut, code := c.run(); code != 0 || errOut != "" || !strings.Contains(out, "no boards registered") {
		t.Errorf("berimbau: exit %d\n%s%s", code, out, errOut)
	}
	if out, _, code := c.run("help"); code != 0 || !strings.Contains(out, "berimbau add <words>") {
		t.Errorf("help: exit %d\n%s", code, out)
	}

	broken := newCLI(t, bin, config+"[store]\nroot = \"store-is-a-file\"\n")
	write(t, filepath.Join(filepath.Dir(filepath.Dir(broken.dir)), "store-is-a-file"), "")
	if _, errOut, code := broken.run("status"); code != 3 || !strings.Contains(errOut, "store: unreachable") {
		t.Errorf("status on an unreadable store: exit %d, %q; want 3", code, errOut)
	}

	badMachine := newCLI(t, bin, "identity = \"github:ana\"\nmachine = \"PC\"\n")
	if _, errOut, code := badMachine.run("status"); code != 1 || !strings.Contains(errOut, `machine: name "PC"`) {
		t.Errorf("status with machine = PC: exit %d, %q", code, errOut)
	}

	outside := &cli{t: t, bin: bin, dir: t.TempDir(), configPath: c.configPath}
	if _, errOut, code := outside.run("status"); code != 1 || !strings.Contains(errOut, "no .berimbau/ directory") {
		t.Errorf("status outside a project: exit %d, %q", code, errOut)
	}

	if _, errOut, code := broken.run("tick"); code != 3 || !strings.Contains(errOut, "store: unreachable") {
		t.Errorf("tick on an unreadable store: exit %d, %q; want 3", code, errOut)
	}

	runs := filepath.Join(c.root(), ".berimbau", "runs")
	err := os.MkdirAll(runs, 0o755)
	var lock *os.File
	if err == nil {
		lock, err = os.OpenFile(filepath.Join(runs, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	}
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if out, _, code := c.run("tick"); code != 0 || out != "tick already running\n" {
		t.Errorf("tick while the lock is held: exit %d, %q", code, out)
	}
}

// TestCLIWithABrokenBoard: a board.toml that does not load still lets a person read
// the board and stop or cancel a card; the commands that need the board refuse.
func TestCLIWithABrokenBoard(t *testing.T) {
	c := newCLI(t, build(t), config)
	c.publish()
	var created card
	c.ok(&created, "add", "--no-take", "a card")
	write(t, filepath.Join(c.root(), ".berimbau", "board.toml"), "bogus = true\n\n[[step]]\nid = \"plan\"\n")
	const boardErr = `unknown key "bogus"`

	for _, args := range [][]string{{"add", "--no-take", "another"}, {"move", created.ID, "plan"}, {"tick"}} {
		if _, errOut, code := c.run(args...); code != 1 || !strings.Contains(errOut, boardErr) {
			t.Errorf("berimbau %v: exit %d, stderr %q; want exit 1 naming the board error", args, code, errOut)
		}
	}

	out, errOut, code := c.run("status", "--json")
	var status struct{ Cards []card }
	if code != 0 || json.Unmarshal([]byte(out), &status) != nil || len(status.Cards) != 1 || status.Cards[0].ID != created.ID {
		t.Fatalf("status: exit %d\n%s", code, out)
	}
	if !strings.Contains(errOut, "warning") || !strings.Contains(errOut, boardErr) {
		t.Errorf("status stderr %q, want a warning naming the board error", errOut)
	}
	if _, _, code := c.run("card", created.ID); code != 0 {
		t.Errorf("card: exit %d", code)
	}

	var stopped, cancelled, view card
	c.ok(&stopped, "stop", created.ID)
	c.ok(&cancelled, "cancel", created.ID)
	c.ok(&view, "card", created.ID)
	var kinds []string
	for _, e := range view.Events {
		kinds = append(kinds, e.Kind)
	}
	if stopped.Status != "stopped" || view.Status != "cancelled" || !slices.Equal(kinds, []string{"card_created", "stopped", "cancelled"}) {
		t.Fatalf("stop = %+v, card = %+v, events %v", stopped, view, kinds)
	}
}

func (c *cli) root() string { return filepath.Dir(filepath.Dir(c.dir)) }

// TestHeldCardShowsTheAgentsQuestion: the built binary, with an agent that leaves a
// question and exits 76, shows it in card and inbox. `go test -v` prints the session.
func TestHeldCardShowsTheAgentsQuestion(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	const question = "Qual banco devo usar para o cadastro de clientes, sabendo que o volume é pequeno " +
		"e ainda não há servidor de banco de dados no projeto: escolha A, B ou C"
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	agent := filepath.Join(root, ".berimbau", "agents", "ask")
	write(t, agent, "#!/bin/sh\nprintf '%s' '{\"text\":{\"summary\":\""+question+"\\nscribe line\"}}' > \"$BERIMBAU_RUN_DIR/meta.json\"\nexit 76\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	show := func(args ...string) string {
		t.Helper()
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), out)
		return out
	}
	show("update", "--yes")
	id := strings.Fields(show("add", "cadastro"))[0]
	var view card
	for end := time.Now().Add(20 * time.Second); view.Status != "awaiting_human" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		show("tick")
		c.ok(&view, "card", id)
	}
	if out := show("card", id); !strings.Contains(out, "\ndetail: "+question+"\n") {
		t.Errorf("card does not show the question")
	}
	show("inbox")
	if out := show("inbox", "--json"); !strings.Contains(out, question) {
		t.Errorf("inbox --json does not carry the question")
	}
}

// TestBackOnARunningCard: the built binary stops a running agent with `back` and the
// next tick starts it again with the reason in BERIMBAU_FEEDBACK.
func TestBackOnARunningCard(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	out := t.TempDir()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	agent := filepath.Join(root, ".berimbau", "agents", "sleeper")
	write(t, agent, "#!/bin/sh\nprintf '%s\\n' \"$(cat \"$BERIMBAU_FEEDBACK\" 2>/dev/null)\" >> '"+filepath.Join(out, "seen")+
		"'\nwhile [ ! -f '"+filepath.Join(out, "go")+"' ]; do sleep 0.05; done\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if o, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, o)
	}
	c.ok(&struct{}{}, "update", "--yes")
	var created card
	c.ok(&created, "add", "a card")
	seen := func(want string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			c.run("tick")
			if b, _ := os.ReadFile(filepath.Join(out, "seen")); string(b) == want {
				return
			}
			if time.Now().After(end) {
				b, _ := os.ReadFile(filepath.Join(out, "seen"))
				t.Fatalf("agent saw %q, want %q", b, want)
			}
		}
	}
	seen("\n")
	if _, errOut, code := c.run("back", created.ID, "use X"); code != 0 {
		t.Fatalf("back: exit %d\n%s", code, errOut)
	}
	seen("\nuse X\n")
	write(t, filepath.Join(out, "go"), "")
	var view card
	for end := time.Now().Add(20 * time.Second); view.Status != "done" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		c.run("tick")
		c.ok(&view, "card", created.ID)
	}
	if view.Status != "done" {
		t.Fatalf("card %+v", view)
	}
}

// TestAddThenOkRoundTrip: the built binary's add creates and takes a card, an agent
// holds it with a question, and ok with no card answers it.
func TestAddThenOkRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	agent := filepath.Join(root, ".berimbau", "agents", "ask")
	write(t, agent, "#!/bin/sh\nexit 76\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	if _, errOut, code := c.run("update", "--yes"); code != 0 {
		t.Fatalf("update: exit %d\n%s", code, errOut)
	}
	var created, view card
	c.ok(&created, "add", "cadastro\nclientes")
	if created.Title != "cadastro" {
		t.Fatalf("add = %+v", created)
	}
	for end := time.Now().Add(20 * time.Second); view.Status != "awaiting_human" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		c.run("tick")
		c.ok(&view, "card", created.ID)
	}
	if view.Status != "awaiting_human" || view.Body != "clientes" {
		t.Fatalf("the card was not held with its body: %+v", view)
	}
	var answered card
	c.ok(&answered, "ok")
	if answered.ID != created.ID {
		t.Fatalf("ok = %+v", answered)
	}
	if _, errOut, code := c.run("ok"); code != 1 || !strings.Contains(errOut, "nothing waits for you to approve") {
		t.Errorf("a second ok: exit %d, %q", code, errOut)
	}
}

// TestWatchForeverPicksUpARejectFromAnotherProcess: the built binary's
// `tick --watch --forever` idles at the gate, ticks the back another process wrote,
// and ends with 0 on SIGTERM. `go test -v` prints the session.
func TestWatchForeverPicksUpARejectFromAnotherProcess(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"),
		"[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"review\"\n\n[[step]]\nid = \"review\"\ngate = \"human\"\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	write(t, filepath.Join(root, ".berimbau", "agents", "ok"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(root, ".berimbau", "agents", "ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	c.ok(&struct{}{}, "update", "--yes")
	var created card
	c.ok(&created, "add", "a card")

	// Both streams in one file, as a terminal shows them.
	log, err := os.Create(filepath.Join(t.TempDir(), "watch.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	watch := exec.Command(c.bin, "tick", "--watch", "--forever", "--interval", "1s")
	watch.Dir = c.dir
	watch.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "BERIMBAU_CONFIG=" + c.configPath}
	watch.Stdout, watch.Stderr = log, log
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	defer watch.Process.Kill() // a no-op once Wait returned
	session := func() string {
		b, err := os.ReadFile(log.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	waitIdle := func(n int) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); strings.Count(session(), "berimbau tick: idle:") < n; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no idle line number %d:\n%s", n, session())
			}
		}
	}

	waitIdle(1)
	time.Sleep(2500 * time.Millisecond) // two polls that find nothing new
	out, errOut, code := c.run("back", created.ID, "redo", "--to", "plan")
	if code != 0 {
		t.Fatalf("back: exit %d\n%s", code, errOut)
	}
	t.Logf("second process: $ berimbau back %s redo --to plan\n%s", created.ID, out)
	waitIdle(2)
	if err := watch.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := watch.Wait(); err != nil {
		t.Errorf("the watch after SIGTERM: %v", err)
	}
	got := session()
	t.Logf("$ berimbau tick --watch --forever --interval 1s   (then SIGTERM, exit %d)\n%s", watch.ProcessState.ExitCode(), got)
	if strings.Count(got, "launch ok") != 2 || strings.Count(got, "berimbau tick: resuming:") != 1 || !strings.Contains(got, "stopped") {
		t.Errorf("session:\n%s", got)
	}
	out, errOut, code = c.run("tick", "--watch")
	t.Logf("$ berimbau tick --watch   (exit %d)\n%s%s", code, out, errOut)
}

// TestAgentReadsTheEnginesConfig:an agent that runs `berimbau report` reads the
// config the engine loaded, not the one in its HOME, which has none.
func TestAgentReadsTheEnginesConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"ship\"\nagents = [{ name = \"shipper\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	write(t, filepath.Join(root, ".berimbau", "agents", "shipper"),
		"#!/bin/sh\nberimbau report \"$BERIMBAU_CARD_ID\" > \"$BERIMBAU_RUN_DIR/report.out\" 2>&1\nexit 0\n")
	if err := os.Chmod(filepath.Join(root, ".berimbau", "agents", "shipper"), 0o755); err != nil {
		t.Fatal(err)
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	c.ok(&struct{}{}, "update", "--yes")
	var created card
	c.ok(&created, "add", "ship", "it")
	var view card
	for end := time.Now().Add(20 * time.Second); view.Status != "done" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		c.ok(&struct{}{}, "tick")
		c.ok(&view, "card", created.ID)
	}
	if view.Status != "done" {
		t.Fatalf("card did not finish: %+v", view)
	}
	outs, _ := filepath.Glob(filepath.Join(root, ".berimbau", "runs", created.ID, "*", "report.out"))
	if len(outs) != 1 {
		t.Fatalf("report outputs %v, want one", outs)
	}
	got, err := os.ReadFile(outs[0])
	if err != nil || !strings.HasPrefix(string(got), "# Report · card "+created.ID+"\n") {
		t.Fatalf("the agent's report: %v\n%s", err, got)
	}
}

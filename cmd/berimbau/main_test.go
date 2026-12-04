package main_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
)

// cli is the built binary, run from a directory below a temp project with
// PATH=/usr/bin:/bin plus the binary's own directory.
type cli struct {
	t          *testing.T
	bin, dir   string
	configPath string
}

func build(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}
	bin := filepath.Join(t.TempDir(), "berimbau")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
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

func TestCLI(t *testing.T) {
	c := newCLI(t, build(t), config)

	var created card
	c.ok(&created, "new", "fix", "the", "login", "--body", "steps to reproduce")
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
	if code != 0 || !strings.Contains(out, created.ID) || !strings.Contains(out, "cancelled") {
		t.Fatalf("status text: exit %d\n%s", code, out)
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
		{nil, 1, "usage:"},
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
	if out, _, code := c.run("help"); code != 0 || !strings.Contains(out, "berimbau new <title>") {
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
	var created card
	c.ok(&created, "new", "a card")
	write(t, filepath.Join(c.root(), ".berimbau", "board.toml"), "bogus = true\n\n[[step]]\nid = \"plan\"\n")
	const boardErr = `unknown key "bogus"`

	for _, args := range [][]string{{"new", "another"}, {"move", created.ID, "plan"}, {"tick"}} {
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

// TestCLITickRunsACardToDone drives real `berimbau __run` supervisors through the
// built binary.
func TestCLITickRunsACardToDone(t *testing.T) {
	c := newCLI(t, build(t), config)
	agent := filepath.Join(c.root(), ".berimbau", "agents", "ok")
	write(t, agent, "#!/bin/sh\necho \"$BERIMBAU_STEP\" >> \""+filepath.Join(c.root(), "ran")+"\"\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.root(), ".berimbau", "board.toml"),
		"[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"build\"\n\n[[step]]\nid = \"build\"\nagents = [{ name = \"ok\" }]\n")
	t.Cleanup(func() { nothingLeft(t, filepath.Join(c.root(), ".berimbau", "runs")) })

	var created card
	c.ok(&created, "new", "ship it")
	var status struct{ Cards []card }
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var res struct {
			Busy  bool
			Cards []struct {
				Card  string
				Acts  []string
				Error string
			}
		}
		c.ok(&res, "tick")
		for _, r := range res.Cards {
			if r.Error != "" {
				t.Fatalf("tick: card %s: %s", r.Card, r.Error)
			}
		}
		c.ok(&status, "status")
		if status.Cards[0].Status == "done" || time.Now().After(end) {
			break
		}
	}
	if len(status.Cards) != 1 || status.Cards[0].Status != "done" || status.Cards[0].Step != "build" {
		t.Fatalf("status = %+v", status)
	}
	if ran, err := os.ReadFile(filepath.Join(c.root(), "ran")); err != nil || string(ran) != "plan\nbuild\n" {
		t.Fatalf("agents ran %q, %v", ran, err)
	}
	var view card
	c.ok(&view, "card", created.ID)
	var kinds []string
	for _, e := range view.Events {
		kinds = append(kinds, e.Kind)
	}
	want := []string{"card_created", "claimed", "run_started", "run_ended", "step_entered", "claimed", "run_started", "run_ended", "card_done"}
	if !slices.Equal(kinds, want) || view.Events[1].Actor.Kind != "engine" || view.Events[1].Actor.Machine != "laptop" {
		t.Fatalf("events %v (claimed by %+v), want %v", kinds, view.Events[1].Actor, want)
	}
}

// nothingLeft fails when a supervisor or an agent group under runs outlives the test.
func nothingLeft(t *testing.T, runs string) {
	var sys proc.OS
	filepath.WalkDir(runs, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != contract.ProcFile {
			return nil
		}
		p, err := contract.ReadProc(filepath.Dir(path))
		if err != nil {
			return nil
		}
		for end := time.Now().Add(10 * time.Second); proc.Alive(sys, p.Supervisor) || sys.GroupAlive(p.PGID()); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Errorf("supervisor %d or group %d outlived the test", p.Supervisor.PID, p.PGID())
				syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
				proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
				break
			}
		}
		return nil
	})
}

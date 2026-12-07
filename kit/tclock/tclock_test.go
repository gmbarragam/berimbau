package tclock_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// python is a python3 that can run the widget. The kit is optional: without one, no test.
func python(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skipf("tclock kit tests need python3: %v", err)
	}
	if out, err := exec.Command(py, "-c", "import tomllib").CombinedOutput(); err != nil {
		t.Skipf("tclock kit tests need python3 >= 3.11: %v\n%s", err, out)
	}
	return py
}

// TestWidgetPython runs the widget's unittest suite (test_widget.py), so go test
// covers the kit like the rest of the repo.
func TestWidgetPython(t *testing.T) {
	cmd := exec.Command(python(t), "-m", "unittest", "-v")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 -m unittest: %v\n%s", err, out)
	}
}

const board = `[[step]]
id = "plan"
next = "build"

[[step]]
id = "build"
agents = [{ name = "scratch" }]
next = "review"

[[step]]
id = "review"
gate = "human"
next = "validate"

[[step]]
id = "validate"
`

// agent asks a person on its first run, and stays busy on the later ones.
const agent = `#!/bin/sh
if mkdir "$BERIMBAU_PROJECT/asked" 2>/dev/null; then
	printf '{"text":{"summary":"%s\\nscribe text"}}' "` + question + `" >"$BERIMBAU_RUN_DIR/meta.json"
	exit 76
fi
printf '{"turns":14,"line":"editing checkout.go"}' >"$BERIMBAU_RUN_DIR/progress.json"
exec sleep 60
`

const question = "Which database should orders use, the Postgres the shop already runs or a new SQLite file?"

// TestWidgetOnARealBoard runs the widget against the real binary on a scratch board
// with a file store, so a change in the JSON of status or inbox breaks here. -v shows
// what both commands and the widget print.
func TestWidgetOnARealBoard(t *testing.T) {
	py := python(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on PATH")
	}
	widget, err := filepath.Abs("tclock-berimbau")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin, shop, home := filepath.Join(dir, "bin"), filepath.Join(dir, "shop"), filepath.Join(dir, "home")
	cfg := filepath.Join(dir, "config.toml")
	write := func(path, data string, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "berimbau"), "berimbau/cmd/berimbau").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	write(cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	write(filepath.Join(shop, ".berimbau", "board.toml"), board, 0o644)
	write(filepath.Join(shop, ".berimbau", "agents", "scratch"), agent, 0o755)
	write(filepath.Join(shop, ".gitignore"), ".berimbau/runs/\n.berimbau/store/\n", 0o644)

	// A whole environment of its own: no user config, and nothing of a run this test is in.
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "xdg"), "BERIMBAU_CONFIG=" + cfg, "NO_COLOR=1", "PYTHONDONTWRITEBYTECODE=1"}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = shop, env
		out, err := cmd.Output()
		if err != nil {
			var stderr []byte
			if e, ok := err.(*exec.ExitError); ok {
				stderr = e.Stderr
			}
			t.Fatalf("%s %v: %v\n%s%s", name, args, err, out, stderr)
		}
		return string(out)
	}
	berimbau := func(args ...string) string { return run(filepath.Join(bin, "berimbau"), args...) }
	run(git, "init", "-q", "-b", "main")
	run(git, "add", ".berimbau", ".gitignore")
	run(git, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "board")
	berimbau("update", "--yes")
	// `stop` ends the agent by the pid the engine started.
	var busy []string
	t.Cleanup(func() {
		for _, id := range busy {
			berimbau("stop", id)
		}
	})

	type card struct{ ID, Title, Step, Status, Reason, Detail string }
	cards := func() map[string]card {
		var s struct{ Cards []card }
		if err := json.Unmarshal([]byte(berimbau("status", "--json")), &s); err != nil {
			t.Fatal(err)
		}
		byTitle := map[string]card{}
		for _, c := range s.Cards {
			byTitle[c.Title] = c
		}
		return byTitle
	}
	tickUntil := func(title, status string) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			berimbau("tick")
			if cards()[title].Status == status {
				return
			}
		}
		t.Fatalf("%q never reached %s: %+v", title, status, cards()[title])
	}
	berimbau("new", "Pick the database for orders", "--take")
	tickUntil("Pick the database for orders", "awaiting_human")
	berimbau("new", "Charge at delivery", "--take")
	tickUntil("Charge at delivery", "running")
	busy = append(busy, cards()["Charge at delivery"].ID)
	berimbau("new", "WhatsApp reminders", "--take")
	berimbau("tick")

	asked := cards()["Pick the database for orders"]
	if asked.Detail != question || asked.Reason != "agent_needs_human" {
		t.Errorf("status: reason %q, detail %q", asked.Reason, asked.Detail)
	}
	inbox := berimbau("inbox", "--json")
	if !strings.Contains(inbox, `"detail": "`+question+`"`) {
		t.Errorf("inbox lacks the question:\n%s", inbox)
	}
	t.Logf("$ berimbau status --json (one card of it)\n%+v", asked)
	t.Logf("$ berimbau inbox --json\n%s", inbox)

	project := shop + "=" + cfg
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--width", "150"}, []string{"1 waits on you · 1 running · 1 queued", "agent_needs_human · " + question[:60] + "…",
			"build 2/4 · turn 14", "queued", "WhatsApp reminders"}},
		{[]string{"--details"}, []string{"agent_needs_human: Which database", "berimbau approve|reject " + asked.ID,
			"plan ✓ ▸ build ● ▸ review ▸ validate", "turn 14 · editing checkout.go"}},
	} {
		out := run(py, append([]string{widget, "--project", project}, c.args...)...)
		t.Logf("$ tclock-berimbau %s\n%s", strings.Join(c.args, " "), out)
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("tclock-berimbau %v lacks %q:\n%s", c.args, want, out)
			}
		}
	}

	// A directory with no board is one line, beside the project that works.
	empty := filepath.Join(dir, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	out := run(py, widget, "--project", project, "--project", empty+"="+cfg)
	t.Logf("$ tclock-berimbau (with a directory that has no board)\n%s", out)
	if !strings.Contains(out, "empty no board") || !strings.Contains(out, "Charge at delivery") {
		t.Errorf("want the board and `empty no board`:\n%s", out)
	}
}

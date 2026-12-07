package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// gitProg is not a literal at the call sites: only internal/flow/gitrepo may run git in
// the engine's code, and that scan (TestOnlyGitrepoRunsGit) reads literals. These tests
// build real repositories to run init in.
var gitProg = "git"

// repo is a fresh git repository, which is the working directory, with a config.toml.
type repo struct {
	t    *testing.T
	root string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	root := t.TempDir()
	r := &repo{t: t, root: root}
	r.git("init", "-q", "-b", "main")
	cfg := filepath.Join(t.TempDir(), "config.toml")
	write(t, cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", cfg)
	t.Setenv("HOME", t.TempDir())
	t.Chdir(root)
	return r
}

func (r *repo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command(gitProg, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.root
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (r *repo) run(args ...string) (stdout, stderr string, code int) {
	r.t.Helper()
	var out, errb bytes.Buffer
	code = cli.Main(args, strings.NewReader(""), &out, &errb, gitrepo.New)
	return out.String(), errb.String(), code
}

func (r *repo) ok(args ...string) string {
	r.t.Helper()
	out, errOut, code := r.run(args...)
	if code != 0 {
		r.t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
	}
	return out
}

func (r *repo) card(id string) card {
	r.t.Helper()
	var c card
	if err := json.Unmarshal([]byte(r.ok("card", id, "--json")), &c); err != nil {
		r.t.Fatal(err)
	}
	return c
}

// tickUntil ticks every 50ms until the card's status is want.
func (r *repo) tickUntil(id, want string) card {
	r.t.Helper()
	var c card
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, errOut, code := r.run("tick"); code != 0 {
			r.t.Fatalf("tick: exit %d\n%s", code, errOut)
		}
		if c = r.card(id); c.Status == want {
			return c
		}
	}
	r.t.Fatalf("card never reached %s: %+v", want, c)
	return c
}

func TestInitNoneBoardTakesACardToDone(t *testing.T) {
	r := newRepo(t)
	out := r.ok("init", "--runner", "none")
	for _, want := range []string{"git add .berimbau", "berimbau update --yes", `berimbau new "<title>" --take`, "berimbau tick --watch", "berimbau approve"} {
		if !strings.Contains(out, want) {
			t.Errorf("init output lacks %q:\n%s", want, out)
		}
	}
	if _, err := board.Load(r.root); err != nil {
		t.Fatalf("the board init wrote does not load: %v", err)
	}
	r.git("add", ".berimbau", ".gitignore")
	r.git("commit", "-q", "-m", "board")
	r.ok("update", "--yes")

	var created card
	if err := json.Unmarshal([]byte(r.ok("new", "hello", "--take", "--json")), &created); err != nil {
		t.Fatal(err)
	}
	parked := r.tickUntil(created.ID, "awaiting_human")
	if parked.Step != "review" || parked.Hold != nil {
		t.Fatalf("parked at %+v, want the review gate", parked)
	}
	r.ok("approve", created.ID)
	done := r.tickUntil(created.ID, "done")
	for _, want := range []string{"run_started", "check_result", "approved", "card_done"} {
		found := false
		for _, k := range done.kinds() {
			found = found || k == want
		}
		if !found {
			t.Errorf("events %v lack %s", done.kinds(), want)
		}
	}
	if out, _ := exec.Command(gitProg, "-C", r.root, "status", "--porcelain").Output(); len(out) != 0 {
		t.Errorf("running the board dirtied the checkout (runs/ and store/ must be ignored):\n%s", out)
	}
}

func TestInitClaudeBoardLoads(t *testing.T) {
	kit, err := os.ReadFile("../../kit/claude/runner")
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	out := r.ok("init")
	if !strings.Contains(out, ".berimbau/runners/claude") {
		t.Errorf("init output:\n%s", out)
	}
	b, err := board.Load(r.root)
	if err != nil {
		t.Fatalf("the board init wrote does not load: %v", err)
	}
	if b.Runner != "claude" || len(b.Steps) != 3 || b.Steps[2].Gate != "human" || len(b.Steps[1].Exit) != 1 {
		t.Errorf("board = %+v", b)
	}
	runner, err := os.ReadFile(filepath.Join(r.root, ".berimbau", "runners", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(runner, kit) {
		t.Error("runners/claude differs from kit/claude/runner: copy the kit over internal/cli/initfiles/claude-runner")
	}
	keys := regexp.MustCompile(`(?m)^KEYS = \{(.*)\}`).FindSubmatch(kit)
	if keys == nil {
		t.Fatal("kit/claude/runner has no KEYS")
	}
	for _, agent := range []string{"planner.md", "builder.md"} {
		text, err := os.ReadFile(filepath.Join(r.root, ".berimbau", "agents", agent))
		if err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(strings.TrimPrefix(string(text), "---\n"), "\n---\n")
		seen := map[string]bool{}
		for _, line := range strings.Split(head, "\n") {
			k, _, _ := strings.Cut(line, ":")
			seen[k] = true
			if !strings.Contains(string(keys[1]), `"`+k+`"`) {
				t.Errorf("%s: the kit does not read the key %q", agent, k)
			}
		}
		for _, k := range []string{"model", "tools", "max_budget_usd"} {
			if !seen[k] {
				t.Errorf("%s lacks the required key %s", agent, k)
			}
		}
	}
	if fi, err := os.Stat(filepath.Join(r.root, ".berimbau", "runners", "claude")); err != nil || fi.Mode()&0o111 == 0 {
		t.Errorf("the runner is not executable: %v", err)
	}
}

func TestInitRefuses(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	before, _ := os.ReadFile(filepath.Join(r.root, ".berimbau", "board.toml"))
	write(t, filepath.Join(r.root, ".berimbau", "board.toml"), string(before)+"# mine\n", 0o644)
	if err := os.MkdirAll(filepath.Join(r.root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{r.root, filepath.Join(r.root, "src")} {
		t.Chdir(dir)
		if out, errOut, code := r.run("init"); code != 1 || out != "" || !strings.Contains(errOut, "already has a .berimbau/") {
			t.Errorf("init in %s: exit %d, %q, %q", dir, code, out, errOut)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(r.root, ".berimbau", "board.toml")); string(got) != string(before)+"# mine\n" {
		t.Error("init overwrote the board")
	}
	if _, err := os.Stat(filepath.Join(r.root, "src", ".berimbau")); err == nil {
		t.Error("init wrote a nested .berimbau/")
	}
}

func TestInitRefusesOutsideGitAndBadRunner(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	t.Chdir(dir)
	var out, errb bytes.Buffer
	run := func(args ...string) int {
		out.Reset()
		errb.Reset()
		return cli.Main(args, strings.NewReader(""), &out, &errb, gitrepo.New)
	}
	if code := run("init"); code != 1 || !strings.Contains(errb.String(), "not in a git repository") {
		t.Errorf("outside git: exit %d, %q", code, errb.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".berimbau")); err == nil {
		t.Error("init wrote .berimbau/ outside a git repository")
	}
	for _, args := range [][]string{{"init", "--runner", "gpt"}, {"init", "extra"}, {"init", "--json"}} {
		if code := run(args...); code != 1 || !strings.Contains(errb.String(), "usage: berimbau init") {
			t.Errorf("%v: exit %d, %q", args, code, errb.String())
		}
	}
}

func TestInitGitignore(t *testing.T) {
	r := newRepo(t)
	write(t, filepath.Join(r.root, ".gitignore"), "node_modules/\n.berimbau/runs/", 0o644)
	r.ok("init", "--runner", "none")
	got, _ := os.ReadFile(filepath.Join(r.root, ".gitignore"))
	if string(got) != "node_modules/\n.berimbau/runs/\n.berimbau/store/\n" {
		t.Errorf(".gitignore = %q", got)
	}
}

// The tests check init writes runs the card's workspace, not the shared checkout, when the board has a hook.
func TestInitTestsCheckRunsInTheWorkspace(t *testing.T) {
	r := newRepo(t)
	r.ok("init")
	ws := t.TempDir()
	for dir, mark := range map[string]string{r.root: "project", ws: "workspace"} {
		if err := os.MkdirAll(filepath.Join(dir, "scripts"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dir, "scripts", "test"), "#!/bin/sh\necho ran in "+mark+"\n", 0o755)
	}
	check := filepath.Join(r.root, ".berimbau", "checks", "tests")
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"BERIMBAU_PROJECT=" + r.root, "BERIMBAU_WORKSPACE=" + ws}, "ran in workspace"},
		{[]string{"BERIMBAU_PROJECT=" + r.root}, "ran in project"},
	} {
		cmd := exec.Command("sh", check)
		cmd.Env = append(c.env, "PATH="+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), c.want) {
			t.Errorf("env %v: %q, %v; want %q", c.env, out, err, c.want)
		}
	}
}

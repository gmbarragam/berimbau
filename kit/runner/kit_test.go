package runner_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/proc"
)

// TestEngineDoesNotDependOnKit: the engine never reaches into kit/, and the binary
// takes only the runner file's bytes from it, through a package that imports embed alone.
func TestEngineDoesNotDependOnKit(t *testing.T) {
	list := func(args ...string) []string {
		t.Helper()
		cmd := exec.Command("go", append([]string{"list"}, args...)...)
		cmd.Dir = filepath.Join("..", "..")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list %v: %v", args, err)
		}
		words := strings.Fields(string(out))
		if len(words) == 0 {
			t.Fatalf("go list %v printed nothing", args)
		}
		return words
	}
	const embedded = "berimbau/kit/runner"
	for _, c := range []struct{ pkg, allowed string }{{"./cmd/berimbau", embedded}, {"./internal/engine", ""}} {
		for _, p := range list("-deps", c.pkg) {
			if (p == "berimbau/kit" || strings.HasPrefix(p, "berimbau/kit/")) && p != c.allowed {
				t.Errorf("%s depends on %s", c.pkg, p)
			}
		}
	}
	if got := list("-f", `{{join .Imports " "}}`, embedded); !slices.Equal(got, []string{"embed"}) {
		t.Errorf("%s imports %v, want only embed", embedded, got)
	}
}

// TestRunnerMetaReadsAsContract runs the runner against the fake claude and reads
// its meta.json with the engine's own reader.
func TestRunnerMetaReadsAsContract(t *testing.T) {
	for _, tool := range []string{"python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("kit tests need %s: %v", tool, err)
		}
	}
	kit, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	board := filepath.Join(project, ".berimbau")
	mustWrite(t, filepath.Join(board, "agents", "a.md"), "---\nharness: claude\nmodel: opus\ntools: Read,Bash\nmax_budget_usd: 0.5\n---\nwork\n")
	mustWrite(t, filepath.Join(board, "agents", "bad.md"), "---\nharness: claude\nmodel: opus\n---\n")
	mustWrite(t, filepath.Join(project, "README.md"), "hi\n")
	gitEnv := []string{"PATH=/usr/bin:/bin", "HOME=" + project, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-qm", "init"}} {
		c := exec.Command("git", args...)
		c.Dir, c.Env = project, gitEnv
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run := func(agent, scenario string) (int, contract.Meta) {
		t.Helper()
		runDir := filepath.Join(board, "runs", agent+"-"+scenario)
		mustWrite(t, filepath.Join(runDir, "card.md"), "do it\n")
		mustWrite(t, filepath.Join(runDir, "params.toml"), "")
		c := exec.Command(filepath.Join(kit, "runner"), "agent", filepath.Join(board, "agents", agent))
		c.Dir = project
		c.Env = []string{
			"PATH=" + filepath.Join(kit, "testdata", "bin") + ":/usr/bin:/bin",
			"HOME=" + t.TempDir(),
			"BERIMBAU_CONTRACT=1", "BERIMBAU_PROJECT=" + project, "BERIMBAU_CARD_ID=c-1",
			"BERIMBAU_CARD=" + filepath.Join(runDir, "card.md"), "BERIMBAU_STEP=build",
			"BERIMBAU_RUN_ID=r", "BERIMBAU_RUN_DIR=" + runDir, "BERIMBAU_ATTEMPT=1",
			"BERIMBAU_APPROVALS=" + filepath.Join(runDir, "approvals.json"),
			"BERIMBAU_PARAMS=" + filepath.Join(runDir, "params.toml"),
			"FAKE_CLAUDE_SCENARIO=" + scenario,
		}
		out, err := c.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("runner: %v\n%s", err, out)
		}
		m, err := contract.ReadMeta(runDir)
		if err != nil {
			t.Fatalf("ReadMeta: %v", err)
		}
		return code, m
	}

	code, m := run("a.md", "done")
	if code != contract.CodeDone {
		t.Fatalf("done scenario exit %d, summary %q", code, m.Text.Summary)
	}
	if m.ResumeToken == "" || m.Resume != "claude --resume "+m.ResumeToken {
		t.Errorf("resume %q token %q", m.Resume, m.ResumeToken)
	}
	if m.Usage == nil || m.Usage.Cost != 0.0441 || m.Usage.Model != "opus" || m.Usage.TokensIn != 1057 {
		t.Errorf("usage %+v (the agent's 0.0421 + the scribe's 0.002)", m.Usage)
	}
	if len(m.Models) != 3 || m.Models[0].Model != "claude-haiku-4-5" || m.Models[1].Model != "claude-haiku-4.5" || m.Models[2].Model != "opus" ||
		m.Models[0].Role != event.RoleScribe || m.Models[1].Role != "" || m.Models[2].Role != "" {
		t.Errorf("models %+v", m.Models)
	}
	if m.Text.Summary != "The agent listed the files.\nIt changed README.md." || m.Text.Decisions != "- kept the old README title" {
		t.Errorf("scribe text %+v", m.Text)
	}
	if !strings.HasPrefix(m.Fingerprint, "git:") || !strings.Contains(m.Text.Changes, "README.md") || m.Text.Summary == "" {
		t.Errorf("fingerprint %q text %+v", m.Fingerprint, m.Text)
	}

	if code, m := run("a.md", "needs_human"); code != contract.CodeNeedsHuman || !strings.HasPrefix(m.Text.Summary, "which database?") {
		t.Errorf("needs_human: exit %d summary %q", code, m.Text.Summary)
	}
	if code, m := run("bad.md", "done"); code != contract.CodeNeedsHuman || !strings.HasPrefix(m.Text.Summary, "runner refused: ") || m.ResumeToken != "" {
		t.Errorf("refusal: exit %d meta %+v", code, m)
	}
}

// TestBerimbauStopEndsRunner: the real berimbau stops a claude-runner agent mid-run.
// The runner exits 143 well inside kill_grace, its usage comes from the SessionEnd
// hook's capture.json, nothing is left in its process group, and no run-dir file holds
// the transcript's email.
func TestBerimbauStopEndsRunner(t *testing.T) {
	bp := newBoard(t, "---\nharness: claude\nmodel: opus\ntools: Read,Bash\nmax_budget_usd: 0.5\n---\nfake-scenario: slow\nwork\n")
	card := bp.newCard()
	runDir := bp.waitFor(func() string {
		for _, p := range bp.glob(".berimbau/runs/*/*/progress.json") {
			if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), `"turns": 1`) {
				return filepath.Dir(p)
			}
		}
		return ""
	})
	started := time.Now()
	bp.run("stop", card, "test stop")
	if took := time.Since(started); took >= 8*time.Second {
		t.Errorf("stop took %s, want < 8s", took)
	}
	ex, err := contract.ReadExit(runDir)
	if err != nil || ex.Code != 143 || ex.Killed || !ex.Stopped {
		t.Errorf("exit.json %+v, %v: want code 143, stopped, not killed", ex, err)
	}
	p, err := contract.ReadProc(runDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(-p.PGID(), 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("agent group %d: kill 0 = %v, want ESRCH (group empty)", p.PGID(), err)
	}
	bp.waitFor(func() string { return map[bool]string{true: "y"}[bp.card(card).Status == "stopped"] })
	var ended *cardEvent
	for _, e := range bp.card(card).Events {
		if e.Kind == "run_ended" {
			ended = &e
		}
	}
	if ended == nil {
		t.Fatal("no run_ended")
	}
	var d struct {
		Outcome  string `json:"outcome"`
		ExitCode int    `json:"exit_code"`
		Usage    struct {
			Cost  float64 `json:"cost"`
			Model string  `json:"model"`
		} `json:"usage"`
		Models []struct {
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(ended.Data, &d); err != nil {
		t.Fatal(err)
	}
	if d.Outcome != "stopped" || d.ExitCode != 143 || d.Usage.Cost != 0.0123 || len(d.Models) != 1 || d.Models[0].Model != "claude-fake-5" {
		t.Errorf("run_ended %s", ended.Data)
	}
	if ended.Text["summary"] != "(stopped)" || !strings.HasPrefix(ended.Text["changes"], "head ") {
		t.Errorf("run_ended text %q", ended.Text)
	}
	filepath.WalkDir(runDir, func(path string, de os.DirEntry, err error) error {
		if err == nil && de.Type().IsRegular() {
			if b, _ := os.ReadFile(path); strings.Contains(string(b), "fake.person@example.com") {
				t.Errorf("%s holds the transcript's email", path)
			}
		}
		return nil
	})
}

// board is a throwaway git project whose board runs .md agents and checks through
// kit/runner/runner with the fake claude first on PATH.
type board struct {
	t        *testing.T
	dir, bin string
	env      []string
}

type cardView struct {
	Status string      `json:"status"`
	Events []cardEvent `json:"events"`
}

type cardEvent struct {
	Kind string            `json:"kind"`
	Data json.RawMessage   `json:"data"`
	Text map[string]string `json:"text"`
}

var (
	binaryOnce sync.Once
	binaryDir  string // set once by sharedBinary, removed by TestMain
	binaryPath string
	binaryErr  error
)

// sharedBinary builds cmd/berimbau once for the whole test run: no test changes the binary,
// and one build per test cost more than the rest of the test.
func sharedBinary(t *testing.T) string {
	t.Helper()
	binaryOnce.Do(func() {
		dir, err := os.MkdirTemp("", "berimbau-kit-bin")
		if err != nil {
			binaryErr = err
			return
		}
		binaryDir, binaryPath = dir, filepath.Join(dir, "berimbau")
		build := exec.Command("go", "build", "-o", binaryPath, "./cmd/berimbau")
		build.Dir = filepath.Join("..", "..")
		if out, err := build.CombinedOutput(); err != nil {
			binaryErr = fmt.Errorf("go build: %w\n%s", err, out)
		}
	})
	if binaryErr != nil {
		t.Fatal(binaryErr)
	}
	return binaryPath
}

func newBoard(t *testing.T, agentMD string) *board {
	t.Helper()
	return newProject(t, map[string]string{
		"board.toml":  "runner = \"claude\"\n\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }]\n",
		"agents/a.md": agentMD,
	})
}

// newProject is newBoard with the given files under .berimbau/ (board.toml included).
func newProject(t *testing.T, files map[string]string) *board {
	t.Helper()
	for _, tool := range []string{"python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("kit tests need %s: %v", tool, err)
		}
	}
	kit, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	b := &board{t: t, dir: filepath.Join(tmp, "proj"), bin: sharedBinary(t)}
	cfg := filepath.Join(tmp, "config.toml")
	mustWrite(t, cfg, "identity = \"github:ana\"\nmachine = \"test\"\ninline_wait = \"0s\"\n[store]\nkind = \"file\"\nroot = \""+filepath.Join(tmp, "store")+"\"\n")
	fakeBin := filepath.Join(kit, "testdata", "bin")
	b.env = []string{"PATH=" + fakeBin + ":/usr/bin:/bin", "HOME=" + filepath.Join(tmp, "home"), "BERIMBAU_CONFIG=" + cfg,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	runner, err := os.ReadFile(filepath.Join(kit, "runner"))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		mustWrite(t, filepath.Join(b.dir, ".berimbau", name), text)
	}
	mustWrite(t, filepath.Join(b.dir, ".berimbau", ".gitignore"), "runs/\n")
	mustWrite(t, filepath.Join(b.dir, "README.md"), "hello\n")
	if err := os.MkdirAll(filepath.Join(b.dir, ".berimbau", "runners"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.dir, ".berimbau", "runners", "claude"), runner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(b.sh("command -v claude")); got != filepath.Join(fakeBin, "claude") {
		t.Fatalf("claude on PATH is %q, not the fake", got)
	}
	t.Cleanup(b.killRuns) // before the first command that can start a run
	b.sh("git init -q -b main && git add -A && git commit -qm board")
	b.run("update", "--yes")
	return b
}

func (b *board) sh(script string) string {
	b.t.Helper()
	c := exec.Command("/bin/sh", "-c", script)
	c.Dir, c.Env = b.dir, b.env
	out, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("sh %q: %v\n%s", script, err, out)
	}
	return string(out)
}

func (b *board) run(args ...string) string {
	b.t.Helper()
	c := exec.Command(b.bin, args...)
	c.Dir, c.Env = b.dir, b.env
	out, err := c.Output()
	if err != nil {
		var stderr []byte
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = ee.Stderr
		}
		b.t.Fatalf("berimbau %v: %v\n%s%s", args, err, out, stderr)
	}
	return string(out)
}

func (b *board) newCard() string {
	var c struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(b.run("add", "card\ndo it", "--json")), &c); err != nil || c.ID == "" {
		b.t.Fatalf("new card: %v", err)
	}
	return c.ID
}

func (b *board) card(id string) cardView {
	var v cardView
	if err := json.Unmarshal([]byte(b.run("card", id, "--json")), &v); err != nil {
		b.t.Fatal(err)
	}
	return v
}

func (b *board) glob(pattern string) []string {
	m, _ := filepath.Glob(filepath.Join(b.dir, pattern))
	return m
}

// boardStall is how long a board may go without any progress (a file of a run appearing,
// changing size or going) before waitFor gives up. A slow machine makes progress slowly, so
// the window restarts on every change; only a board that stands still for this long is stuck.
// It is far over one tick plus one supervisor start under a single starved CPU.
const boardStall = 30 * time.Second

// waitFor ticks until f returns non-empty, for as long as the board makes progress.
func (b *board) waitFor(f func() string) string {
	b.t.Helper()
	v, err := waitProgress(boardStall, 50*time.Millisecond, func() (string, string) {
		b.run("tick")
		return f(), b.progress()
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

// progress fingerprints what the board's runs have written: the names and sizes of every
// file under .berimbau/runs.
func (b *board) progress() string {
	var sb strings.Builder
	filepath.WalkDir(filepath.Join(b.dir, ".berimbau", "runs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			size := int64(-1)
			if info, err := d.Info(); err == nil {
				size = info.Size()
			}
			fmt.Fprintf(&sb, "%s %d\n", p, size)
		}
		return nil
	})
	return sb.String()
}

// waitProgress polls step every poll until it returns a non-empty value. step returns that
// value and a fingerprint of the world; the stall window restarts whenever the fingerprint
// changes. A world that stands still for stall is an error naming the last fingerprint.
func waitProgress(stall, poll time.Duration, step func() (string, string)) (string, error) {
	last, since := "", time.Now()
	for {
		v, state := step()
		if v != "" {
			return v, nil
		}
		if state != last {
			last, since = state, time.Now()
		} else if time.Since(since) > stall {
			return "", fmt.Errorf("no progress for %v; last state seen:\n%s", stall, last)
		}
		time.Sleep(poll)
	}
}

// killRuns ends every agent run and check job a test left, and returns only once their
// supervisors and agent groups are gone, so nothing still writes into the temp dir when
// t.TempDir removes it. It signals only what a proc.json records.
func (b *board) killRuns() {
	b.t.Helper()
	var sys proc.OS
	termed := map[event.ProcID]bool{}
	// A hang guard: past a run's kill_grace and a launch's 30 s.
	for end := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		late, left := time.Now().After(end), 0
		filepath.WalkDir(filepath.Join(b.dir, ".berimbau", "runs"), func(path string, de fs.DirEntry, err error) error {
			if err != nil || de.Name() != contract.SpecFile {
				return nil // no runs/ yet, or not a run or job directory
			}
			dir := filepath.Dir(path)
			p, err := contract.ReadProc(dir)
			if err != nil {
				if launching(dir) {
					left++
					if late {
						b.t.Errorf("cleanup: %s has no proc.json: %v", dir, err)
					}
				}
				return nil
			}
			alive := proc.Alive(sys, p.Supervisor)
			group := p.Agent.PID > 1 && sys.GroupAlive(p.PGID()) // no agent when exec failed
			if !alive && !group {
				return nil
			}
			left++
			switch {
			case late:
				b.t.Errorf("cleanup: %s: supervisor alive %t, agent group alive %t; killing", dir, alive, group)
				if alive {
					syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
				}
				proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
			case alive && !termed[p.Supervisor]:
				termed[p.Supervisor] = true
				syscall.Kill(p.Supervisor.PID, syscall.SIGTERM)
			case !alive: // nobody else will end this group
				proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
			}
			return nil
		})
		if left == 0 || late {
			return
		}
	}
}

// launching reports a run directory with no proc.json whose supervisor may still start
// an agent: the launch deadline is ahead, or a supervisor passed it and holds the lock.
func launching(dir string) bool {
	s, err := contract.ReadSpec(dir)
	if err != nil {
		return false
	}
	if now, err := proc.Now(); err == nil && !s.LaunchByMono.Reached(now) {
		return true
	}
	_, lockErr := os.Stat(filepath.Join(dir, contract.SupervisorLock))
	_, exitErr := os.Stat(filepath.Join(dir, contract.ExitFile))
	return lockErr == nil && exitErr != nil
}

// TestCleanupEndsASlowAgent: when killRuns returns, a run's supervisor and agent group
// are gone. Calling it again, or on a board with no runs, does nothing.
func TestCleanupEndsASlowAgent(t *testing.T) {
	b := newBoard(t, "---\nharness: claude\nmodel: opus\ntools: Read,Bash\nmax_budget_usd: 0.5\n---\nfake-scenario: slow\nwork\n")
	(&board{t: t, dir: b.dir}).killRuns() // no runs/ directory yet
	b.newCard()
	dir := b.waitFor(func() string {
		for _, p := range b.glob(".berimbau/runs/*/*/progress.json") {
			if raw, err := os.ReadFile(p); err == nil && strings.Contains(string(raw), `"turns": 1`) {
				return filepath.Dir(p)
			}
		}
		return ""
	})
	b.cleanupEnds(dir)
	b.killRuns()
}

// TestCleanupEndsASlowCheck: the same for a check job, which lives deeper under runs/.
func TestCleanupEndsASlowCheck(t *testing.T) {
	b := newProject(t, map[string]string{
		"board.toml":       "runner = \"claude\"\n\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }]\nexit = [{ check = \"review\" }]\n",
		"agents/a.md":      "---\nharness: claude\nmodel: opus\ntools: Read\nmax_budget_usd: 0.5\n---\nwork\n",
		"checks/review.md": "---\nharness: claude\nmodel: opus\ntools: Read\nmax_budget_usd: 0.2\n---\nfake-scenario: check_slow\nreview\n",
	})
	b.newCard()
	dir := b.waitFor(func() string {
		for _, p := range b.glob(".berimbau/runs/*/jobs/*/*/proc.json") {
			return filepath.Dir(p)
		}
		return ""
	})
	b.cleanupEnds(dir)
}

// cleanupEnds calls killRuns on a live run and wants its processes gone on return.
func (b *board) cleanupEnds(dir string) {
	b.t.Helper()
	var sys proc.OS
	p, err := contract.ReadProc(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	if !proc.Alive(sys, p.Supervisor) || !sys.GroupAlive(p.PGID()) {
		b.t.Fatalf("the run in %s ended before the cleanup", dir)
	}
	b.killRuns()
	if proc.Alive(sys, p.Supervisor) {
		b.t.Errorf("supervisor %d alive after the cleanup", p.Supervisor.PID)
	}
	if sys.GroupAlive(p.PGID()) {
		b.t.Errorf("agent group %d alive after the cleanup", p.PGID())
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

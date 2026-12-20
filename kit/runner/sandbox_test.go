package runner_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const notInstalled = "sandbox: ai-jail is set but ai-jail is not installed"

// jailed is a throwaway git project, a run dir outside it and a PATH directory that holds
// only the named programs, so no test reaches a tool the machine has.
type jailed struct {
	t                                              *testing.T
	kit, project, board, runDir, bin, log, harness string
	env                                            []string
}

// newJailed puts python3, git, sh and the given fakes on PATH: claude, pi, agy, ai-jail, bwrap.
func newJailed(t *testing.T, fakes ...string) *jailed {
	t.Helper()
	kit, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	j := &jailed{t: t, kit: kit, project: filepath.Join(tmp, "proj"), runDir: filepath.Join(tmp, "run"),
		bin: filepath.Join(tmp, "bin"), log: filepath.Join(tmp, "ai-jail.log"), harness: filepath.Join(tmp, "harness.log")}
	j.board = filepath.Join(j.project, ".berimbau")
	for _, d := range []string{j.bin, j.runDir, filepath.Join(j.board, "pi")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		if err := os.Symlink(target, filepath.Join(j.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"python3", "git", "sh"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("kit tests need %s: %v", tool, err)
		}
		link(path, tool)
	}
	for _, name := range fakes {
		if name != "ai-jail" && name != "bwrap" {
			link(filepath.Join(kit, "testdata", "bin", name), name)
			continue
		}
		src, err := os.ReadFile(filepath.Join(kit, "testdata", "jail", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(j.bin, name), src, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(j.project, "README.md"), "hi\n")
	mustWrite(t, filepath.Join(j.runDir, "card.md"), "do it\n")
	j.env = []string{"PATH=" + j.bin, "HOME=" + filepath.Join(tmp, "home"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"BERIMBAU_CONTRACT=1", "BERIMBAU_PROJECT=" + j.project, "BERIMBAU_CARD_ID=c-1",
		"BERIMBAU_CARD=" + filepath.Join(j.runDir, "card.md"), "BERIMBAU_STEP=build", "BERIMBAU_ATTEMPT=1",
		"BERIMBAU_RUN_DIR=" + j.runDir,
		"FAKE_AI_JAIL_LOG=" + j.log, "FAKE_CLAUDE_LOG=" + j.harness, "FAKE_PI_LOG=" + j.harness,
		"FAKE_AGY_LOG=" + j.harness}
	j.git("init", "-q", "-b", "main")
	j.git("add", "-A")
	j.git("commit", "-qm", "init")
	return j
}

func (j *jailed) git(args ...string) {
	j.t.Helper()
	// A commit starts git maintenance, which newer git leaves running in the background: its
	// files would come and go under a test that compares the project's.
	c := exec.Command("git", append([]string{"-c", "maintenance.auto=false"}, args...)...)
	c.Dir, c.Env = j.project, j.env
	if out, err := c.CombinedOutput(); err != nil {
		j.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestSetupCommitStartsNoMaintenance(t *testing.T) {
	j := newJailed(t)
	trace := filepath.Join(t.TempDir(), "trace")
	j.env = append(j.env, "GIT_TRACE="+trace)
	j.git("commit", "-q", "--allow-empty", "-m", "again")
	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "maintenance run") {
		t.Errorf("a setup commit started maintenance:\n%s", raw)
	}
}

// run runs the runner in mode "agent" or "check" on an agent file with these frontmatter
// lines added, and returns the exit and the output.
func (j *jailed) run(mode, frontmatter string, env ...string) (int, string) {
	j.t.Helper()
	md := filepath.Join(j.board, mode+".md")
	mustWrite(j.t, md, "---\nmodel: opus\ntools: Read\nmax_budget_usd: 0.5\n"+frontmatter+"---\nwork\n")
	c := exec.Command(filepath.Join(j.kit, "runner"), mode, md)
	c.Dir, c.Env = j.project, append(append([]string{}, j.env...), env...)
	out, err := c.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	} else if err != nil {
		j.t.Fatalf("runner: %v\n%s", err, out)
	}
	return 0, string(out)
}

func lines(path string) []string {
	raw, _ := os.ReadFile(path)
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
}

// jailCalls is the argv of every ai-jail call, in order.
func (j *jailed) jailCalls() [][]string {
	j.t.Helper()
	var calls [][]string
	for _, l := range lines(j.log) {
		var argv []string
		if err := json.Unmarshal([]byte(l), &argv); err != nil {
			j.t.Fatal(err)
		}
		calls = append(calls, argv)
	}
	return calls
}

func (j *jailed) meta() (m struct {
	Sandbox string `json:"sandbox"`
	Text    struct {
		Summary string `json:"summary"`
		Changes string `json:"changes"`
	} `json:"text"`
}) {
	j.t.Helper()
	raw, err := os.ReadFile(filepath.Join(j.runDir, "meta.json"))
	if err != nil {
		j.t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		j.t.Fatal(err)
	}
	return m
}

// split cuts a wrapped call at its -- into ai-jail's own options and the harness argv.
func split(t *testing.T, call []string, harness string) (opts, argv []string) {
	t.Helper()
	i := slices.Index(call, "--")
	want := []string{"--harness", harness, "--agent-state", "--worktree", "--protect-git-metadata"}
	if i < len(want) || !slices.Equal(call[:len(want)], want) || i+1 == len(call) || filepath.Base(call[i+1]) != harness {
		t.Fatalf("not a wrapped %s call: %q", harness, call)
	}
	return call[:i], call[i+1:]
}

// values are the values of every `flag` in opts, in order.
func values(opts []string, flag string) []string {
	var out []string
	for i, o := range opts {
		if o == flag && i+1 < len(opts) {
			out = append(out, opts[i+1])
		}
	}
	return out
}

func TestSandboxOffNeverCallsAiJail(t *testing.T) {
	j := newJailed(t, "claude", "ai-jail", "bwrap")
	if code, out := j.run("agent", "harness: claude\n"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if calls := j.jailCalls(); calls != nil {
		t.Errorf("ai-jail was called: %q", calls)
	}
	if m := j.meta(); m.Sandbox != "" {
		t.Errorf("meta.json sandbox %q", m.Sandbox)
	}
}

func TestSandboxWrapsAgentAndScribe(t *testing.T) {
	j := newJailed(t, "claude", "ai-jail", "bwrap")
	if code, out := j.run("agent", "harness: claude\nsandbox: ai-jail\nsandbox_hosts: a.example, b.example\n"); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	calls := j.jailCalls()
	if len(calls) != 3 || !slices.Equal(calls[0], []string{"capabilities", "--json"}) {
		t.Fatalf("ai-jail calls %q", calls)
	}
	opts, argv := split(t, calls[1], "claude")
	if got := values(opts, "--allow-host"); !slices.Equal(got, []string{"a.example", "b.example"}) {
		t.Errorf("hosts %q", got)
	}
	if got := values(opts, "--rw-map"); !slices.Equal(got, []string{j.runDir}) {
		t.Errorf("--rw-map %q, want the run dir", got)
	}
	if got := values(opts, "--map"); !slices.Equal(got, []string{filepath.Join(j.kit, "runner")}) {
		t.Errorf("--map %q, want the runner file", got)
	}
	if argv[1] != "-p" || !slices.Contains(argv, "--session-id") || !slices.Contains(argv, "stream-json") ||
		argv[len(argv)-1] != filepath.Join(j.runDir, "system.md") {
		t.Errorf("claude argv after -- %q", argv)
	}
	if _, scribe := split(t, calls[2], "claude"); !slices.Contains(scribe, "--safe-mode") {
		t.Errorf("the third call is not the scribe: %q", scribe)
	}
	if m := j.meta(); m.Sandbox != "ai-jail" {
		t.Errorf("meta.json sandbox %q", m.Sandbox)
	}
}

func TestSandboxWrapsPiAndAgy(t *testing.T) {
	for _, harness := range []string{"pi", "agy"} {
		t.Run(harness, func(t *testing.T) {
			j := newJailed(t, harness, "ai-jail", "bwrap")
			code, out := j.run("agent", "harness: "+harness+"\nsandbox: ai-jail\n",
				"FAKE_PI_SCENARIO=done", "FAKE_AGY_SCENARIO=read")
			if code != 0 {
				t.Fatalf("exit %d: %s", code, out)
			}
			calls := j.jailCalls()
			if len(calls) != 3 {
				t.Fatalf("want capabilities, the agent and the scribe: %q", calls)
			}
			split(t, calls[2], harness)
			opts, _ := split(t, calls[1], harness)
			want := []string{filepath.Join(j.kit, "runner")}
			rw := []string{j.runDir}
			if harness == "pi" {
				want = append(want, filepath.Join(j.board, "pi"))
				rw = append(rw, filepath.Join(j.board, "runs", "pi-sessions"))
			}
			if got := values(opts, "--map"); !slices.Equal(got, want) {
				t.Errorf("--map %q, want %q", got, want)
			}
			if got := values(opts, "--rw-map"); !slices.Equal(got, rw) {
				t.Errorf("--rw-map %q, want %q", got, rw)
			}
		})
	}
}

func TestSandboxWrapsCheck(t *testing.T) {
	j := newJailed(t, "claude", "ai-jail", "bwrap")
	code, out := j.run("check", "harness: claude\nsandbox: ai-jail\n", "FAKE_CLAUDE_SCENARIO=check_pass")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	calls := j.jailCalls()
	if len(calls) != 2 {
		t.Fatalf("ai-jail calls %q", calls)
	}
	opts, argv := split(t, calls[1], "claude")
	rw := values(opts, "--rw-map")
	if len(rw) != 1 || !strings.HasPrefix(filepath.Base(rw[0]), "berimbau-check-") ||
		argv[len(argv)-1] != filepath.Join(rw[0], "system.md") {
		t.Errorf("--rw-map %q, want the check's temporary run dir", rw)
	}
}

func TestSandboxPluginsAndMcpAreMappedReadOnly(t *testing.T) {
	j := newJailed(t, "claude", "ai-jail", "bwrap")
	mcp, plugin := filepath.Join(j.board, "mcp.json"), filepath.Join(j.board, "plugins", "p")
	maps := func(frontmatter string) []string {
		t.Helper()
		os.Remove(j.log)
		if code, out := j.run("agent", "harness: claude\nsandbox: ai-jail\n"+frontmatter); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		calls := j.jailCalls()
		if len(calls) < 2 {
			t.Fatalf("ai-jail calls %q", calls)
		}
		opts, _ := split(t, calls[1], "claude")
		return values(opts, "--map")
	}
	if got := maps(""); slices.Contains(got, mcp) || slices.Contains(got, plugin) {
		t.Errorf("--map %q names paths that do not exist", got)
	}
	mustWrite(t, mcp, `{"mcpServers":{}}`)
	mustWrite(t, filepath.Join(plugin, "plugin.json"), "{}")
	if got := maps("plugins: p\n"); !slices.Equal(got, []string{filepath.Join(j.kit, "runner"), mcp, plugin}) {
		t.Errorf("--map %q", got)
	}
}

// refused wants exit 76, a summary or output naming every `want`, and no harness call.
func (j *jailed) refused(mode, frontmatter string, env []string, want ...string) string {
	j.t.Helper()
	code, out := j.run(mode, frontmatter, env...)
	if code != 76 {
		j.t.Errorf("%s %q: exit %d, want 76: %s", mode, frontmatter, code, out)
	}
	if mode == "agent" {
		if s := j.meta().Text.Summary; !strings.HasPrefix(s, "runner refused: ") {
			j.t.Errorf("summary %q", s)
		}
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			j.t.Errorf("output %q does not say %q", out, w)
		}
	}
	if calls := lines(j.harness); calls != nil {
		j.t.Errorf("a harness was called: %q", calls)
	}
	return out
}

func TestSandboxMissingAiJail(t *testing.T) {
	j := newJailed(t, "claude", "agy", "bwrap")
	j.refused("agent", "harness: claude\nsandbox: ai-jail\n", nil)
	if s := j.meta().Text.Summary; s != "runner refused: "+notInstalled {
		t.Errorf("summary %q", s)
	}
	out := j.refused("agent", "harness: agy, claude\nsandbox: ai-jail\n", nil, notInstalled)
	if n := strings.Count(out, notInstalled); n != 1 {
		t.Errorf("the reason appears %d times: %q", n, out)
	}
}

func TestSandboxMissingBwrap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap is ai-jail's backend on Linux only")
	}
	j := newJailed(t, "claude", "ai-jail")
	j.refused("agent", "harness: claude\nsandbox: ai-jail\n", nil, "bwrap", "install bubblewrap")
}

func TestSandboxCapabilitiesRefusals(t *testing.T) {
	const ok = `{"schema_version":1,"features":{"harness_flag":true}}`
	for _, c := range []struct{ name, caps, code, want string }{
		{"exit 3", ok, "3", "exited 3 (required_grant)"},
		{"exit 4", ok, "4", "exited 4 (blocked)"},
		{"exit 5", ok, "5", "exited 5 (backend_unavailable)"},
		{"exit 1", ok, "1", "exited 1"},
		{"empty", "", "0", "did not print a JSON object"},
		{"not JSON", "usage: ai-jail", "0", "usage: ai-jail"},
		{"a list", "[]", "0", "did not print a JSON object"},
		{"schema 2", `{"schema_version":2,"features":{"harness_flag":true}}`, "0", "schema_version 2"},
		{"no harness flag", `{"schema_version":1,"features":{"harness_flag":false}}`, "0", "harness_flag False"},
		{"harness flag missing", `{"schema_version":1,"features":{}}`, "0", "harness_flag None"},
		{"features missing", `{"schema_version":1,"harness_flag":true}`, "0", "harness_flag None"},
		{"features not an object", `{"schema_version":1,"features":["harness_flag"]}`, "0", "harness_flag None"},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := newJailed(t, "claude", "ai-jail", "bwrap")
			env := []string{"FAKE_AI_JAIL_CAPS=" + c.caps, "FAKE_AI_JAIL_CODE=" + c.code}
			j.refused("agent", "harness: claude\nsandbox: ai-jail\n", env, c.want)
			if c.name == "exit 3" {
				j.refused("check", "harness: claude\nsandbox: ai-jail\n", env, c.want)
			}
		})
	}
}

func TestSandboxKeyValidation(t *testing.T) {
	for _, c := range []struct{ frontmatter, want string }{
		{"sandbox: firejail\n", "sandbox must be ai-jail"},
		{"sandbox:\n", "sandbox must be ai-jail"},
		{"sandbox_hosts: a.example\n", "without sandbox"},
		{"sandbox: ai-jail\nsandbox_hosts:\n", "sandbox_hosts is empty"},
		{"sandbox: ai-jail\nsandbox_hosts: -x\n", "bad sandbox host"},
		{"sandbox: ai-jail\nsandbox_hosts: a.example,\n", "empty item"},
		{"sandbox: ai-jail\nsandbox: ai-jail\n", "given twice"},
	} {
		j := newJailed(t, "claude", "ai-jail", "bwrap")
		j.refused("agent", "harness: claude\n"+c.frontmatter, nil, c.want)
		if calls := j.jailCalls(); calls != nil {
			t.Errorf("%q: ai-jail was called: %q", c.frontmatter, calls)
		}
	}
}

func TestSandboxExcludesMaskOnce(t *testing.T) {
	j := newJailed(t, "claude", "ai-jail", "bwrap")
	exclude := filepath.Join(j.project, ".git", "info", "exclude")
	mustWrite(t, exclude, "keep") // no trailing newline
	mustWrite(t, filepath.Join(j.project, ".ai-jail"), "")
	for range 2 {
		if code, out := j.run("agent", "harness: claude\nsandbox: ai-jail\n"); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	}
	if got := lines(exclude); !slices.Equal(got, []string{"keep", ".ai-jail"}) {
		t.Errorf("info/exclude %q", got)
	}
	// .berimbau/agent.md is the one untracked file left
	if c := j.meta().Text.Changes; !strings.HasSuffix(c, "untracked: 1") {
		t.Errorf("changes count .ai-jail: %q", c)
	}
}

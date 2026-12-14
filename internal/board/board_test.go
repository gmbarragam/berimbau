package board_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/board"
)

const sample = `
min_engine = "0.1.0"

[defaults]
max_attempts  = 4
timeout       = "10m"
on_exhausted  = "failed"

[[step]]
id     = "fix"
agents = [
  { name = "fixer-ui", when = [{ check = "touches-frontend" }], params = { lang = "ts" } },
  { name = "fixer", isolated_home = true },
]
enter  = [{ check = "pr-exists" }]
exit   = [{ check = "review", params = { strict = true } }]
gate   = "human"
owner  = "github:login"
role   = "execution"
next   = "validate"
requires = ["claude>=2"]
max_attempts = 2
check_timeout = "5m"

[[step]]
id   = "validate"
role = "validation"
exit = [{ check = "review" }]
`

// project writes board.toml into a temp project with every agent and check the
// sample names, as executables.
func project(t *testing.T, boardTOML string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range []string{"agents/fixer-ui", "agents/fixer", "checks/touches-frontend", "checks/pr-exists", "checks/review"} {
		write(t, filepath.Join(root, ".berimbau", f), "#!/bin/sh\nexit 0\n", 0o755)
	}
	write(t, filepath.Join(root, ".berimbau", "board.toml"), boardTOML, 0o644)
	return root
}

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSample(t *testing.T) {
	root := project(t, sample)
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.StepIDs(); strings.Join(got, ",") != "fix,validate" {
		t.Fatalf("steps = %v", got)
	}
	fix, _ := b.Step("fix")
	if fix.Gate != "human" || fix.Next != "validate" || !fix.Agents[1].IsolatedHome || fix.Agents[0].Params["lang"] != "ts" {
		t.Fatalf("fix = %+v", fix)
	}
	if v, _ := b.Step("validate"); v.Gate != "none" || v.Role != "validation" || fix.Role != "execution" {
		t.Fatalf("validate gate %q role %q, fix role %q", v.Gate, v.Role, fix.Role)
	}

	argv, sha, err := b.Agent("fixer")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != filepath.Join(root, ".berimbau", "agents", "fixer") {
		t.Fatalf("argv = %v", argv)
	}
	if want := sha256.Sum256([]byte("#!/bin/sh\nexit 0\n")); sha != hex.EncodeToString(want[:]) {
		t.Fatalf("sha = %q, want the file's sha256", sha)
	}
	if _, err := b.Check("review"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check("missing"); err == nil {
		t.Fatal("Check(missing) = nil error")
	}
}

func TestLimitsResolution(t *testing.T) {
	b, err := board.Load(project(t, sample))
	if err != nil {
		t.Fatal(err)
	}
	fix := board.Resolved{MaxAttempts: 2, MaxResumes: 2, Timeout: 10 * time.Minute, CheckTimeout: 5 * time.Minute, OnExhausted: "failed", Weight: 1}
	validate := board.Resolved{MaxAttempts: 4, MaxResumes: 2, Timeout: 10 * time.Minute, CheckTimeout: 15 * time.Minute, OnExhausted: "failed", Weight: 1}
	if got := b.Limits("fix"); got != fix {
		t.Errorf("Limits(fix) = %+v, want %+v (step over defaults)", got, fix)
	}
	if got := b.Limits("validate"); got != validate {
		t.Errorf("Limits(validate) = %+v, want %+v (defaults over engine)", got, validate)
	}

	bare, err := board.Load(project(t, "[[step]]\nid = \"only\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	engine := board.Resolved{MaxAttempts: 3, MaxResumes: 2, Timeout: 30 * time.Minute, CheckTimeout: 15 * time.Minute, OnExhausted: "awaiting_human", Weight: 1}
	if got := bare.Limits("only"); got != engine {
		t.Errorf("Limits(only) = %+v, want the engine defaults %+v", got, engine)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, tc := range []struct {
		name, toml string
		want       []string
	}{
		{"no steps", `min_engine = "0.1.0"`, []string{"at least one"}},
		{"duplicate id", "[[step]]\nid = \"a\"\nagents = [{ name = \"fixer\" }]\n[[step]]\nid = \"a\"\nagents = [{ name = \"fixer\" }]\n",
			[]string{`step "a": duplicate id`}},
		{"bad id charset", "[[step]]\nid = \"Fix\"\n", []string{`step "Fix": id must match`}},
		{"bad next", "[[step]]\nid = \"a\"\nnext = \"nowhere\"\n", []string{`next "nowhere" is not a step`}},
		{"agentless cycle", "[[step]]\nid = \"a\"\nnext = \"b\"\n[[step]]\nid = \"b\"\nnext = \"a\"\n",
			[]string{"a → b → a", "cycle with no agent"}},
		{"self loop", "[[step]]\nid = \"a\"\nnext = \"a\"\n", []string{"a → a"}},
		{"min_engine not semver", "min_engine = \"1.2\"\n[[step]]\nid = \"a\"\n", []string{`min_engine "1.2" must be MAJOR.MINOR.PATCH`}},
		{"bad gate", "[[step]]\nid = \"a\"\ngate = \"robot\"\n", []string{`gate "robot" must be none or human`}},
		{"bad role", "[[step]]\nid = \"a\"\nrole = \"review\"\n", []string{`role "review" must be plan, execution or validation`}},
		{"bare owner", "[[step]]\nid = \"a\"\nowner = \"ana\"\n", []string{`step "a": owner "ana" must be github:<login>`}},
		{"uppercase owner", "[[step]]\nid = \"a\"\nowner = \"github:Ana\"\n", []string{`owner "github:Ana"`}},
		{"bad on_exhausted in defaults", "[defaults]\non_exhausted = \"retry\"\n[[step]]\nid = \"a\"\n",
			[]string{"[defaults]", `on_exhausted "retry"`}},
		{"bad on_exhausted in step", "[[step]]\nid = \"a\"\non_exhausted = \"retry\"\n", []string{`step "a"`, `on_exhausted "retry"`}},
		{"numeric timeout", "[[step]]\nid = \"a\"\ntimeout = 30\n", []string{"timeout"}},
		{"missing agent", "[[step]]\nid = \"a\"\nagents = [{ name = \"ghost\" }]\n", []string{`agent "ghost": .berimbau/agents/ghost does not exist`}},
		{"missing check", "[[step]]\nid = \"a\"\nexit = [{ check = \"ghost\" }]\n", []string{`check "ghost": .berimbau/checks/ghost does not exist`}},
		{"missing when check", "[[step]]\nid = \"a\"\nagents = [{ name = \"fixer\", when = [{ check = \"ghost\" }] }]\n",
			[]string{`check "ghost"`}},
		{"workspace outside the project", "workspace = \"../ws\"\n[[step]]\nid = \"a\"\n", []string{`workspace: "../ws" must be a path inside the project`}},
		{"absolute workspace", "workspace = \"/bin/true\"\n[[step]]\nid = \"a\"\n", []string{`workspace: "/bin/true" must be a path inside the project`}},
		{"missing workspace", "workspace = \"bin/ws\"\n[[step]]\nid = \"a\"\n", []string{"workspace: bin/ws does not exist"}},
		{"unknown top key", "colour = \"red\"\n[[step]]\nid = \"a\"\n", []string{`unknown key "colour"`}},
		{"unknown step key", "[[step]]\nid = \"a\"\nmax_attempt = 3\n", []string{`unknown key "step.max_attempt"`}},
		{"unknown agent key", "[[step]]\nid = \"a\"\nagents = [{ name = \"fixer\", isolated = true }]\n", []string{"unknown key", "isolated"}},
		{"sanitized step id", "[[step]]\nid = \"task-breakdown-and-plan\"\n",
			[]string{`step "task-breakdown-and-plan"`, "sanitizer", `rule matches "sk-breakdown-and-plan"`}},
		{"sanitized agent name", "[[step]]\nid = \"review\"\nagents = [{ name = \"risk-assessment-reviewer\" }]\n",
			[]string{`step "review": agent name "risk-assessment-reviewer"`, "sanitizer", `rule matches "sk-assessment-reviewer"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := project(t, tc.toml)
			write(t, filepath.Join(root, ".berimbau", "agents", "risk-assessment-reviewer"), "#!/bin/sh\n", 0o755)
			_, err := board.Load(root)
			if err == nil {
				t.Fatal("Load = nil error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestLoadRejectsNonExecutable(t *testing.T) {
	root := project(t, "[[step]]\nid = \"a\"\nexit = [{ check = \"plain\" }]\n")
	write(t, filepath.Join(root, ".berimbau", "checks", "plain"), "#!/bin/sh\n", 0o644)
	if _, err := board.Load(root); err == nil || !strings.Contains(err.Error(), "not an executable file") {
		t.Fatalf("Load = %v, want a not-executable error", err)
	}
}

func TestWorkspaceHook(t *testing.T) {
	root := project(t, "workspace = \"bin/ws\"\n[[step]]\nid = \"a\"\n")
	write(t, filepath.Join(root, "bin", "ws"), "#!/bin/sh\n", 0o644)
	if _, err := board.Load(root); err == nil || !strings.Contains(err.Error(), "workspace: bin/ws is not an executable file") {
		t.Fatalf("Load = %v, want a not-executable error", err)
	}
	if err := os.Chmod(filepath.Join(root, "bin", "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.WorkspaceHook(); got != filepath.Join(root, "bin", "ws") {
		t.Fatalf("WorkspaceHook = %q", got)
	}
	if got := (&board.Board{Root: root}).WorkspaceHook(); got != "" {
		t.Fatalf("WorkspaceHook without the key = %q, want none", got)
	}
}

func TestAgentCycleIsFine(t *testing.T) {
	toml := "[[step]]\nid = \"fix\"\nagents = [{ name = \"fixer\" }]\nnext = \"review\"\n[[step]]\nid = \"review\"\nexit = [{ check = \"review\" }]\nnext = \"fix\"\n"
	if _, err := board.Load(project(t, toml)); err != nil {
		t.Fatal(err)
	}
}

func TestEngineBelow(t *testing.T) {
	for _, tc := range []struct {
		v, min string
		below  bool
	}{
		{"0.1.0", "0.1.0", false}, {"0.1.0", "0.2.0", true}, {"0.10.0", "0.9.9", false}, {"1.0.0", "0.99.99", false},
		{"0.1.0", "9.0.0", true}, {"0.1.9", "0.1.10", true}, {"0.1.0", "1.0", true}, {"0.1.0", "x", true},
	} {
		if got := board.EngineBelow(tc.v, tc.min); got != tc.below {
			t.Errorf("EngineBelow(%q, %q) = %v, want %v", tc.v, tc.min, got, tc.below)
		}
	}
}

// TestEngineBelowOrdersBuilds: a build of main is above the release it follows and
// below the next one, by its count of commits as a number; the commit does not order.
func TestEngineBelowOrdersBuilds(t *testing.T) {
	ascending := []string{"0.1.0", "0.1.0-9-gffff000", "0.1.0-10-g0000aaa", "0.1.1", "0.2.0", "0.2.0-1-gabcd123"}
	for i, v := range ascending {
		for j, min := range ascending {
			if got := board.EngineBelow(v, min); got != (i < j) {
				t.Errorf("EngineBelow(%q, %q) = %v, want %v", v, min, got, i < j)
			}
		}
	}
	if board.EngineBelow("0.1.0-9-gaaaa", "0.1.0-9-gbbbb") {
		t.Error("two builds with one count are not equal")
	}
	for _, junk := range []string{"0.1.0-9", "0.1.0-gabcd", "0.1.0-9-gxyz1", "0.1.0-9-gabcd-dirty", "0.0.0-snapshot.abc"} {
		if !board.EngineBelow(junk, "0.1.0") {
			t.Errorf("EngineBelow(%q, 0.1.0) = false, want true", junk)
		}
	}
	for _, min := range []string{"0.1.0", "0.1.0-9-gffff000"} {
		if got, err := board.MinEngine([]byte("min_engine = \"" + min + "\"\n")); err != nil || got != min {
			t.Errorf("MinEngine(%q) = %q, %v", min, got, err)
		}
	}
}

func TestEngineBelowDevMeetsAny(t *testing.T) {
	if board.EngineBelow("dev", "9.9.9") {
		t.Error(`a "dev" build is below 9.9.9`)
	}
}

func TestEngineBelowOtherJunkIsBelow(t *testing.T) {
	for _, v := range []string{"1.2", "", "dev-1"} {
		if !board.EngineBelow(v, "0.1.0") {
			t.Errorf("EngineBelow(%q, 0.1.0) = false, want true", v)
		}
	}
}

func TestParseReadsStepsAndAgents(t *testing.T) {
	// No file backs the agent, and the unknown key is not Parse's to refuse.
	b, err := board.Parse([]byte("new_key = 1\n[[step]]\nid = \"fix\"\nagents = [{ name = \"absent\" }]\n[[step]]\nid = \"review\"\n"))
	if err != nil || !slices.Equal(b.StepIDs(), []string{"fix", "review"}) || b.Steps[0].Agents[0].Name != "absent" {
		t.Fatalf("Parse = %+v, %v", b, err)
	}
	if b, err := board.Parse(nil); err != nil || len(b.Steps) != 0 {
		t.Fatalf("Parse of nothing = %+v, %v", b, err)
	}
	for _, bad := range []string{"[[step]\n", "[[step]]\nid = 5\n"} {
		if b, err := board.Parse([]byte(bad)); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", bad, b)
		}
	}
}

func TestMinEngineReadsOnlyThatKey(t *testing.T) {
	got, err := board.MinEngine([]byte("min_engine = \"9.0.0\"\nfuture_key = 1\n[[step]]\nid = \"a\"\nnew_thing = true\n"))
	if err != nil || got != "9.0.0" {
		t.Fatalf("MinEngine = %q, %v", got, err)
	}
	if _, err := board.MinEngine([]byte("min_engine = \"9\"\n")); err == nil {
		t.Fatal("MinEngine accepted a min_engine that is not MAJOR.MINOR.PATCH")
	}
}

// mdProject is a project whose agent "a" and check "c" are .md files run by runners/r.
func mdProject(t *testing.T, boardTOML string) string {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, ".berimbau", "runners", "r"), "#!/bin/sh\necho \"$@\"\n", 0o755)
	write(t, filepath.Join(root, ".berimbau", "agents", "a.md"), "---\nmodel: x\n---\nfix it\n", 0o644)
	write(t, filepath.Join(root, ".berimbau", "agents", "b.md"), "---\nmodel: y\n---\nplan it\n", 0o644)
	write(t, filepath.Join(root, ".berimbau", "checks", "c.md"), "---\nmodel: x\n---\nreview it\n", 0o644)
	write(t, filepath.Join(root, ".berimbau", "board.toml"), boardTOML, 0o644)
	return root
}

const mdBoard = "runner = \"r\"\n[[step]]\nid = \"s\"\nagents = [{ name = \"a\" }, { name = \"b\" }]\nexit = [{ check = \"c\" }]\n"

func TestMarkdownAgentRunsByRunner(t *testing.T) {
	root := mdProject(t, mdBoard)
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	dot := filepath.Join(root, ".berimbau")
	argv, _, err := b.Agent("a")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(dot, "runners", "r"), "agent", filepath.Join(dot, "agents", "a.md")}; !slices.Equal(argv, want) {
		t.Fatalf("Agent argv = %q, want %q", argv, want)
	}
	argv, err = b.Check("c")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(dot, "runners", "r"), "check", filepath.Join(dot, "checks", "c.md")}; !slices.Equal(argv, want) {
		t.Fatalf("Check argv = %q, want %q", argv, want)
	}
}

func TestMarkdownAgentHashCoversRunnerAndMarkdown(t *testing.T) {
	root := mdProject(t, mdBoard)
	dot := filepath.Join(root, ".berimbau")
	hash := func() string {
		t.Helper()
		b, err := board.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		_, sha, err := b.Agent("a")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	first := hash()
	write(t, filepath.Join(dot, "agents", "b.md"), "---\nmodel: z\n---\nplan more\n", 0o644)
	if got := hash(); got != first {
		t.Fatalf("editing agent b changed a's hash: %s → %s", first, got)
	}
	write(t, filepath.Join(dot, "runners", "r"), "#!/bin/sh\necho runner v2 \"$@\"\n", 0o755)
	second := hash()
	if second == first {
		t.Fatal("editing the runner left a's hash unchanged")
	}
	write(t, filepath.Join(dot, "agents", "a.md"), "---\nmodel: x\n---\nfix it well\n", 0o644)
	if got := hash(); got == second {
		t.Fatal("editing a.md left its hash unchanged")
	}
}

// The hash is length-prefixed: moving bytes from the end of the runner to the start
// of the md must not give the same hash.
func TestMarkdownAgentHashIsLengthPrefixed(t *testing.T) {
	root := mdProject(t, mdBoard)
	dot := filepath.Join(root, ".berimbau")
	hash := func(runner, md string) string {
		t.Helper()
		write(t, filepath.Join(dot, "runners", "r"), runner, 0o755)
		write(t, filepath.Join(dot, "agents", "a.md"), md, 0o644)
		b, err := board.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		_, sha, err := b.Agent("a")
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	if hash("#!/bin/sh\nab", "cd") == hash("#!/bin/sh\na", "bcd") {
		t.Fatal("hash ignores where the runner ends and the md begins")
	}
}

func TestMarkdownAgentRejects(t *testing.T) {
	for _, tc := range []struct {
		name, toml string
		setup      func(dot string)
		want       []string
	}{
		{"both forms", mdBoard, func(dot string) {
			write(t, filepath.Join(dot, "agents", "a"), "#!/bin/sh\n", 0o755)
		}, []string{`agent "a": both .berimbau/agents/a and .berimbau/agents/a.md exist`}},
		{"both check forms", mdBoard, func(dot string) {
			write(t, filepath.Join(dot, "checks", "c"), "#!/bin/sh\n", 0o755)
		}, []string{`check "c": both .berimbau/checks/c and .berimbau/checks/c.md exist`}},
		{"no runner", strings.TrimPrefix(mdBoard, "runner = \"r\"\n"), nil,
			[]string{`agent "a": .berimbau/agents/a.md needs runner`, `check "c": .berimbau/checks/c.md needs runner`}},
		{"runner not a safe name", strings.Replace(mdBoard, `"r"`, `"R"`, 1), nil, []string{`runner name "R" must match`}},
		{"runner missing", strings.Replace(mdBoard, `"r"`, `"ghost"`, 1), nil,
			[]string{`runner "ghost": .berimbau/runners/ghost does not exist`}},
		{"runner not executable", mdBoard, func(dot string) {
			os.Chmod(filepath.Join(dot, "runners", "r"), 0o644)
		}, []string{`runner "r": .berimbau/runners/r is not an executable file`}},
		{"runner a directory", mdBoard, func(dot string) {
			os.Remove(filepath.Join(dot, "runners", "r"))
			os.MkdirAll(filepath.Join(dot, "runners", "r"), 0o755)
		}, []string{`runner "r": .berimbau/runners/r is not an executable file`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := mdProject(t, tc.toml)
			if tc.setup != nil {
				tc.setup(filepath.Join(root, ".berimbau"))
			}
			_, err := board.Load(root)
			if err == nil {
				t.Fatal("Load = nil error")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

// A board with a runner still runs plain executable agents as before, hashed as their file.
func TestPlainAgentBesideRunner(t *testing.T) {
	root := project(t, "runner = \"r\"\n"+sample)
	write(t, filepath.Join(root, ".berimbau", "runners", "r"), "#!/bin/sh\n", 0o755)
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	argv, sha, err := b.Agent("fixer")
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte("#!/bin/sh\nexit 0\n"))
	if len(argv) != 1 || sha != hex.EncodeToString(want[:]) {
		t.Fatalf("Agent(fixer) = %q, %s; want the file alone and its sha256", argv, sha)
	}
}

package board_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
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
next   = "validate"
requires = ["claude>=2"]
max_attempts = 2
check_timeout = "5m"

[[step]]
id   = "validate"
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
	if v, _ := b.Step("validate"); v.Gate != "none" {
		t.Fatalf("validate gate = %q, want the default none", v.Gate)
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
	fix := board.Resolved{MaxAttempts: 2, MaxResumes: 2, Timeout: 10 * time.Minute, CheckTimeout: 5 * time.Minute, OnExhausted: "failed"}
	validate := board.Resolved{MaxAttempts: 4, MaxResumes: 2, Timeout: 10 * time.Minute, CheckTimeout: 15 * time.Minute, OnExhausted: "failed"}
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
	engine := board.Resolved{MaxAttempts: 3, MaxResumes: 2, Timeout: 30 * time.Minute, CheckTimeout: 15 * time.Minute, OnExhausted: "awaiting_human"}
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

func TestMinEngineReadsOnlyThatKey(t *testing.T) {
	got, err := board.MinEngine([]byte("min_engine = \"9.0.0\"\nfuture_key = 1\n[[step]]\nid = \"a\"\nnew_thing = true\n"))
	if err != nil || got != "9.0.0" {
		t.Fatalf("MinEngine = %q, %v", got, err)
	}
	if _, err := board.MinEngine([]byte("min_engine = \"9\"\n")); err == nil {
		t.Fatal("MinEngine accepted a min_engine that is not MAJOR.MINOR.PATCH")
	}
}

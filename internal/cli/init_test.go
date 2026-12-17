package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"berimbau/internal/board"
	"berimbau/internal/cli"
	"berimbau/internal/config"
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
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Chdir(root)
	r.waitAtCleanup()
	return r
}

// waitAtCleanup holds the removal of the test's temporary directories until the
// supervisors and agents this repository launched have ended.
func (r *repo) waitAtCleanup() {
	r.t.Cleanup(func() { nothingLeft(r.t, filepath.Join(r.root, ".berimbau", "runs")) })
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command(gitProg, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = r.root
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// put writes a file of the repository, executable when it is a script.
func (r *repo) put(name, text string) {
	r.t.Helper()
	p := filepath.Join(r.root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	write(r.t, p, text, 0o755)
}

func (r *repo) read(name string) string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.root, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

func (r *repo) commit(msg string) {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", msg)
}

// publish commits the board and makes it the active flow, which add needs.
func (r *repo) publish() {
	r.t.Helper()
	r.commit("board")
	r.ok("update", "--yes")
}

// sh runs a script of the project as the engine would, and returns its output and status.
func (r *repo) sh(env []string, args ...string) (string, int) {
	r.t.Helper()
	cmd := exec.Command("sh", args...)
	cmd.Dir = r.root
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1", "BERIMBAU_PROJECT=" + r.root}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		r.t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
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

// fakeGH puts a PATH that has git and, when script is not empty, that gh and no other.
func fakeGH(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	for _, tool := range []string{"git", "sh", "head", "cat"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("no %s on PATH", tool)
		}
		if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	if script != "" {
		write(t, filepath.Join(bin, "gh"), "#!/bin/sh\n"+script, 0o755)
	}
	t.Setenv("PATH", bin)
}

func TestInitPicksPlatform(t *testing.T) {
	const works = "echo \"$@\" >> \"$GH_LOG\"\necho '{\"name\":\"r\"}'\n"
	const fails = "echo \"$@\" >> \"$GH_LOG\"\necho 'not logged in' >&2\necho second >&2\nexit 1\n"
	for _, c := range []struct {
		name, origin, gh, platform, why string
		asked                           bool
	}{
		{"no origin", "", works, "local", "there is no origin remote", false},
		{"not github", "https://gitlab.com/o/r.git", works, "local", "origin is not on GitHub", false},
		{"a local path", "/srv/github.com/r.git", works, "local", "origin is not on GitHub", false},
		{"lookalike", "https://github.com.evil.example/o/r.git", works, "local", "origin is not on GitHub", false},
		{"lookalike scp", "git@github.com.evil.example:o/r.git", works, "local", "origin is not on GitHub", false},
		{"https", "https://github.com/o/r.git", works, "github", "origin is on GitHub and gh works", true},
		{"scp", "git@github.com:o/r.git", works, "github", "origin is on GitHub and gh works", true},
		{"ssh", "ssh://git@github.com/o/r", works, "github", "origin is on GitHub and gh works", true},
		{"gh fails", "https://github.com/o/r.git", fails, "local", "gh repo view failed: not logged in\n", true},
		{"no gh", "https://github.com/o/r.git", "", "local", "gh is not on PATH", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			if c.origin != "" {
				r.git("remote", "add", "origin", c.origin)
			}
			log := filepath.Join(t.TempDir(), "gh.log")
			t.Setenv("GH_LOG", log)
			fakeGH(t, c.gh)
			out := r.ok("init", "--test", "true")
			if !strings.HasPrefix(out, "platform "+c.platform+": ") || !strings.Contains(out, c.why) {
				t.Errorf("want platform %s because %q:\n%s", c.platform, c.why, out)
			}
			if strings.Contains(out, "berimbau ok") {
				t.Errorf("neither template has a gate:\n%s", out)
			}
			next := map[string]string{"local": "git merge card/<id8>", "github": "git commit -m \"add berimbau board\" && git push"}[c.platform]
			if !strings.Contains(out, next) {
				t.Errorf("next steps lack %q:\n%s", next, out)
			}
			asked, _ := os.ReadFile(log)
			if c.asked != (string(asked) == "repo view --json name\n") || (!c.asked && len(asked) != 0) {
				t.Errorf("gh was asked %q, want asked=%v", asked, c.asked)
			}
		})
	}
}

func TestInitPlatformFlag(t *testing.T) {
	t.Run("github without origin", func(t *testing.T) {
		r := newRepo(t)
		out := r.ok("init", "--platform", "github", "--test", "true")
		for _, want := range []string{"platform github: forced by --platform", "warning: the pr, review and validate steps need", "gh auth login", "no origin remote"} {
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
		}
		if !strings.Contains(r.read(".berimbau/board.toml"), `id = "validate"`) {
			t.Error("the board is not github's")
		}
	})
	t.Run("local with a GitHub origin", func(t *testing.T) {
		r := newRepo(t)
		r.git("remote", "add", "origin", "git@github.com:o/r.git")
		fakeGH(t, "echo '{}'\n")
		out := r.ok("init", "--platform", "local", "--test", "true")
		if !strings.HasPrefix(out, "platform local: forced by --platform") || strings.Contains(r.read(".berimbau/board.toml"), `id = "pr"`) {
			t.Errorf("want local:\n%s", out)
		}
	})
}

func TestInitBoardsLoad(t *testing.T) {
	want := map[string]string{
		"local": "plan [planner] [] []; build [builder] [] [tests]; review [fixer] [] [tests review]",
		"github": "plan [planner] [] []; build [builder] [] [tests]; pr [shipper] [] [pr-synced]; " +
			"review [fixer] [] [merged-tests review pr-synced]; validate [] [] [pr-synced]",
	}
	for flow, steps := range want {
		for _, runner := range []string{"claude", "none"} {
			t.Run(flow+" "+runner, func(t *testing.T) {
				r := newRepo(t)
				r.ok("init", "--platform", flow, "--runner", runner)
				b, err := board.Load(r.root)
				if err != nil {
					t.Fatalf("the board init wrote does not load: %v", err)
				}
				if b.Workspace != ".berimbau/workspace" || (b.Runner == "claude") != (runner == "claude") {
					t.Errorf("workspace %q, runner %q", b.Workspace, b.Runner)
				}
				if l := b.Limits("build"); l.MaxResumes != 1 || l.MaxAttempts != 2 {
					t.Errorf("limits %+v", l)
				}
				if l := b.Limits("review"); l.MaxAttempts != 3 {
					t.Errorf("review limits %+v", l)
				}
				if l := b.Limits("pr"); flow == "github" && l.Weight != 0 {
					t.Errorf("pr weighs %d, want 0", l.Weight)
				}
				r.commit("board")
				r.ok("update", "--yes")
				var m struct {
					Steps []struct {
						ID, Gate            string
						Agents, Enter, Exit []string
					}
				}
				if err := json.Unmarshal([]byte(r.ok("flow", "--json")), &m); err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, s := range m.Steps {
					got = append(got, fmt.Sprintf("%s %v %v %v", s.ID, s.Agents, s.Enter, s.Exit))
					if s.Gate != "" && s.Gate != "none" {
						t.Errorf("step %s has the gate %q", s.ID, s.Gate)
					}
				}
				if strings.Join(got, "; ") != steps {
					t.Errorf("steps\n%s\nwant\n%s", strings.Join(got, "; "), steps)
				}
			})
		}
	}
}

// autoMergeFiles are what --auto-merge adds, with their modes.
var autoMergeFiles = map[string]fs.FileMode{
	".berimbau/agents/merger": 0o755, ".berimbau/checks/merged": 0o755,
	".berimbau/two-way-door": 0o755, ".berimbau/auto-merge": 0o644,
}

func TestInitAutoMergeWritesTheFourPieces(t *testing.T) {
	const steps = "validate [] [] [pr-synced]; merge [merger] [pr-synced] [merged]"
	for _, runner := range []string{"claude", "none"} {
		t.Run(runner, func(t *testing.T) {
			r := newRepo(t)
			before := time.Now()
			r.ok("init", "--platform", "github", "--runner", runner, "--test", "true", "--auto-merge")
			after := time.Now()
			for name, mode := range autoMergeFiles {
				fi, err := os.Stat(filepath.Join(r.root, name))
				if err != nil {
					t.Fatal(err)
				}
				if (fi.Mode()&0o111 != 0) != (mode&0o111 != 0) {
					t.Errorf("%s has mode %v, want %v", name, fi.Mode(), mode)
				}
			}
			b, err := board.Load(r.root)
			if err != nil {
				t.Fatalf("the board init wrote does not load: %v", err)
			}
			if b.Workspace == "" {
				t.Error("no workspace")
			}
			r.commit("board")
			r.ok("update", "--yes")
			var m struct {
				Steps []struct {
					ID                  string
					Agents, Enter, Exit []string
				}
			}
			if err := json.Unmarshal([]byte(r.ok("flow", "--json")), &m); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range m.Steps {
				got = append(got, fmt.Sprintf("%s %v %v %v", s.ID, s.Agents, s.Enter, s.Exit))
			}
			if !strings.HasSuffix(strings.Join(got, "; "), steps) {
				t.Errorf("steps\n%s\nwant to end with\n%s", strings.Join(got, "; "), steps)
			}
			if toml := r.read(".berimbau/board.toml"); !strings.Contains(toml, "next = \"merge\"\n") {
				t.Errorf("validate does not go to merge:\n%s", toml)
			}
			var lines []string
			for _, l := range strings.Split(r.read(".berimbau/auto-merge"), "\n") {
				if l != "" && !strings.HasPrefix(l, "#") {
					lines = append(lines, l)
				}
			}
			policy := func(now time.Time) string {
				return "enabled = false; review_by = " + now.AddDate(0, 0, 30).Format("2006-01-02") + "; stop_on_revert = true"
			}
			if got := strings.Join(lines, "; "); got != policy(before) && got != policy(after) {
				t.Errorf("policy %q, want %q", got, policy(after))
			}
		})
	}
}

func TestInitWithoutAutoMergeWritesNoMergeStep(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--test", "true")
	for name := range autoMergeFiles {
		if _, err := os.Stat(filepath.Join(r.root, name)); !os.IsNotExist(err) {
			t.Errorf("%s: %v, want no such file", name, err)
		}
	}
	toml := r.read(".berimbau/board.toml")
	if strings.Contains(toml, `"merge"`) || strings.Contains(toml, "auto-merge") || !strings.Contains(toml, "a green PR; you merge it.\n") {
		t.Errorf("want the board without a merge step:\n%s", toml)
	}
}

func TestInitAutoMergeRefusesLocal(t *testing.T) {
	for _, c := range []struct {
		name, why string
		args      []string
	}{
		{"forced", "the local platform has none", []string{"--platform", "local"}},
		{"detected", "there is no origin remote", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			out, errOut, code := r.run(append([]string{"init", "--auto-merge", "--test", "true"}, c.args...)...)
			if code == 0 || !strings.Contains(errOut, "--auto-merge needs a GitHub repository") || !strings.Contains(errOut, c.why) {
				t.Errorf("exit %d, want a refusal saying %q:\n%s%s", code, c.why, out, errOut)
			}
			for _, name := range []string{".berimbau", ".gitignore"} {
				if _, err := os.Stat(filepath.Join(r.root, name)); !os.IsNotExist(err) {
					t.Errorf("%s: %v, want nothing written", name, err)
				}
			}
		})
	}
}

func TestInitAutoMergeBaseBranch(t *testing.T) {
	r := newRepo(t)
	r.git("checkout", "-q", "-b", "trunk")
	r.commit("start")
	r.git("update-ref", "refs/remotes/origin/trunk", "HEAD")
	r.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	r.ok("init", "--platform", "github", "--test", "true", "--auto-merge")
	merger := r.read(".berimbau/agents/merger")
	if !strings.Contains(merger, "\nbase='trunk'\ndoor='.berimbau/two-way-door'\n") || strings.Contains(merger, "origin/main") {
		t.Errorf("the merger does not use trunk and init's door:\n%s", merger)
	}
	if door := r.read(".berimbau/two-way-door"); !strings.Contains(door, "\nbase='trunk'\n") || !strings.Contains(door, "origin/$base}") {
		t.Errorf("the door does not default to origin/trunk:\n%s", door)
	}
}

func TestInitAutoMergeNextSteps(t *testing.T) {
	r := newRepo(t)
	out := r.ok("init", "--platform", "github", "--test", "true", "--auto-merge")
	for _, want := range []string{"auto-merge is off", "enabled = true in .berimbau/auto-merge", "commit and\npush, then `berimbau update --yes`"} {
		if !strings.Contains(out, want) {
			t.Errorf("next steps lack %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "green pull request; you merge it") {
		t.Errorf("next steps do not allow for the merge step:\n%s", out)
	}
}

func TestInitNextNamesTheService(t *testing.T) {
	out := newRepo(t).ok("init", "--runner", "none")
	_, next, ok := strings.Cut(out, "\nnext:\n")
	if !ok {
		t.Fatalf("init prints no next: block:\n%s", out)
	}
	next, _, _ = strings.Cut(next, "\n\n")
	last := -1
	for _, step := range []string{"berimbau update --yes", "berimbau service install", "berimbau add"} {
		at := strings.Index(next, step)
		if at <= last {
			t.Errorf("%q at %d, want it after %d:\n%s", step, at, last, next)
		}
		last = at
	}
}

func TestInitRunnerNoneNextSteps(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		r := newRepo(t)
		out := r.ok("init", "--runner", "none", "--platform", "local")
		if strings.Contains(out, "git merge card/") || !strings.Contains(out, "With the claude runner") {
			t.Errorf("the echo agents make no branch:\n%s", out)
		}
	})
	t.Run("github", func(t *testing.T) {
		r := newRepo(t)
		r.git("remote", "add", "origin", "git@github.com:o/r.git")
		fakeGH(t, "echo '{}'\n")
		out := r.ok("init", "--runner", "none")
		if strings.Contains(out, "green pull request; you merge it") || !strings.Contains(out, "origin/main") ||
			!strings.Contains(out, "With the claude runner") {
			t.Errorf("the echo agents open no pull request:\n%s", out)
		}
	})
}

func TestInitClaudeBoardLoads(t *testing.T) {
	kit, err := os.ReadFile("../../kit/runner/runner")
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`(?m)^KEYS = \{(.*)\}`).FindSubmatch(kit)
	if keys == nil {
		t.Fatal("kit/runner/runner has no KEYS")
	}
	placeholder := regexp.MustCompile(`@[A-Z_]+@`)
	for _, flow := range []string{"local", "github"} {
		t.Run(flow, func(t *testing.T) {
			r := newRepo(t)
			r.ok("init", "--platform", flow, "--test", "true")
			if _, err := board.Load(r.root); err != nil {
				t.Fatalf("the board init wrote does not load: %v", err)
			}
			if r.read(".berimbau/runners/claude") != string(kit) {
				t.Error("runners/claude differs from kit/runner/runner: init must write kit/runner's Script unchanged")
			}
			var mds int
			err := filepath.WalkDir(filepath.Join(r.root, ".berimbau"), func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				rel, _ := filepath.Rel(filepath.Join(r.root, ".berimbau"), p)
				fi, err := d.Info()
				if err != nil {
					return err
				}
				if plain := strings.HasSuffix(rel, ".md") || rel == "board.toml"; plain == (fi.Mode()&0o111 != 0) {
					t.Errorf("%s has mode %v", rel, fi.Mode())
				}
				if rel == "runners/claude" {
					return nil
				}
				text := r.read(".berimbau/" + rel)
				if found := placeholder.FindString(text); found != "" {
					t.Errorf("%s keeps the placeholder %s", rel, found)
				}
				for _, banned := range []string{"go test", "ai-memory", "Co-Authored-By", "Mutation", "gh pr merge"} {
					if strings.Contains(text, banned) {
						t.Errorf("%s mentions %q", rel, banned)
					}
				}
				if !strings.HasSuffix(rel, ".md") {
					return nil
				}
				mds++
				head, _, _ := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
				seen := map[string]bool{}
				for _, line := range strings.Split(head, "\n") {
					k, _, _ := strings.Cut(line, ":")
					seen[k] = true
					if !strings.Contains(string(keys[1]), `"`+k+`"`) {
						t.Errorf("%s: the kit does not read the key %q", rel, k)
					}
				}
				for _, k := range []string{"harness", "model", "tools", "max_budget_usd"} {
					if !seen[k] {
						t.Errorf("%s lacks the required key %s", rel, k)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]int{"local": 4, "github": 5}[flow]; mds != want {
				t.Errorf("%d .md files, want %d", mds, want)
			}
			for _, agent := range []string{"builder.md", "fixer.md"} {
				text := r.read(".berimbau/agents/" + agent)
				for _, allow := range []string{"Bash(sh .berimbau/checks/tests)", "Bash(sh .berimbau/bin/evidence *)"} {
					if !strings.Contains(text, allow) {
						t.Errorf("%s does not allow %s", agent, allow)
					}
				}
			}
			if flow == "github" {
				shipper := r.read(".berimbau/agents/shipper.md")
				for _, cmd := range []string{"gh pr create", "gh pr edit --body-file -"} {
					if !regexp.MustCompile(`berimbau report \{\{card_id\}\} --pr-body \| ` + cmd).MatchString(shipper) {
						t.Errorf("the shipper's %q does not pipe report {{card_id}} --pr-body", cmd)
					}
				}
			}
		})
	}
}

func TestInitBaseBranch(t *testing.T) {
	for _, c := range []struct {
		base  string
		setup func(*repo)
	}{
		{"master", func(r *repo) { r.git("symbolic-ref", "HEAD", "refs/heads/master") }},
		// origin/HEAD wins over the branch checked out.
		{"trunk", func(r *repo) { r.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk") }},
	} {
		t.Run(c.base, func(t *testing.T) {
			r := newRepo(t)
			c.setup(r)
			r.ok("init", "--platform", "github", "--test", "true")
			for file, want := range map[string]string{
				"workspace":           "base='" + c.base + "'",
				"checks/evidence":     "base='" + c.base + "'",
				"checks/merged-tests": "base='" + c.base + "'",
				"checks/pr-synced":    "base='" + c.base + "'",
				"checks/review.md":    "git diff origin/" + c.base + "...HEAD",
				"agents/fixer.md":     "git merge --no-edit origin/" + c.base,
				"agents/shipper.md":   "gh pr create --base " + c.base + " ",
			} {
				if !strings.Contains(r.read(".berimbau/"+file), want) {
					t.Errorf("%s lacks %q", file, want)
				}
			}
		})
	}
}

func TestInitDetectsTests(t *testing.T) {
	npm := `{"scripts":{"test":"jest"}}`
	unittestFile := "import unittest\n\nclass T(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(2, 1 + 1)\n"
	for _, c := range []struct {
		name    string
		files   map[string]string
		args    []string
		command string
		from    string
	}{
		{"scripts/test first", map[string]string{"scripts/test": "", "go.mod": "", "package.json": npm}, nil, "sh scripts/test", "scripts/test"},
		{"go", map[string]string{"go.mod": "module x", "package.json": npm}, nil, "go test ./...", "go.mod"},
		{"npm", map[string]string{"package.json": npm, "pytest.ini": ""}, nil, "npm test", "package.json"},
		{"npm placeholder", map[string]string{"package.json": `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`}, nil, "", ""},
		{"pytest.ini", map[string]string{"pytest.ini": ""}, nil, "pytest", "pytest.ini"},
		{"conftest", map[string]string{"conftest.py": ""}, nil, "pytest", "conftest.py"},
		{"pyproject", map[string]string{"pyproject.toml": "[tool.pytest.ini_options]\n"}, nil, "pytest", "pyproject.toml"},
		{"empty", nil, nil, "", ""},
		{"--test wins", map[string]string{"scripts/test": ""}, []string{"--test", "make check"}, "make check", "--test"},
		{"unittest", map[string]string{"test_calc.py": unittestFile}, nil, "python3 -m unittest", "test_calc.py"},
		{"first unittest file by name", map[string]string{"test_a.py": "", "test_c.py": unittestFile, "test_b.py": unittestFile}, nil, "python3 -m unittest", "test_b.py"},
		{"pytest-style functions", map[string]string{"test_calc.py": "def test_add():\n    assert 1 + 1 == 2\n"}, nil, "", ""},
		{"empty test file", map[string]string{"test_calc.py": ""}, nil, "", ""},
		{"unittest only under tests/", map[string]string{"tests/test_calc.py": unittestFile}, nil, "", ""},
		{"conftest over unittest", map[string]string{"test_calc.py": unittestFile, "conftest.py": ""}, nil, "pytest", "conftest.py"},
		{"scripts/test over unittest", map[string]string{"test_calc.py": unittestFile, "scripts/test": ""}, nil, "sh scripts/test", "scripts/test"},
		{"--test over unittest", map[string]string{"test_calc.py": unittestFile}, []string{"--test", "make check"}, "make check", "--test"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			for name, text := range c.files {
				r.put(name, text)
			}
			out := r.ok(append([]string{"init"}, c.args...)...)
			check := r.read(".berimbau/checks/tests")
			if c.command == "" {
				if !strings.Contains(out, "test command: not detected") || !strings.Contains(out, "warning: init cannot tell") ||
					!strings.Contains(check, "# init could not tell") {
					t.Errorf("undetected:\n%s\n%s", out, check)
				}
				said, code := r.sh(nil, ".berimbau/checks/tests")
				if code != 0 || !strings.Contains(said, "NOT CHECKED") {
					t.Errorf("the check said %q, %d", said, code)
				}
				return
			}
			if !strings.Contains(out, "test command: "+c.command+" (from "+c.from+")") || !strings.Contains(check, "\n(\n"+c.command+"\n) 2>&1\n") {
				t.Errorf("want %q:\n%s\n%s", c.command, out, check)
			}
		})
	}
}

func TestInitRunnerNoneRunsTheTestCommand(t *testing.T) {
	r := newRepo(t)
	const command = "echo ran-it; exit 3"
	out := r.ok("init", "--runner", "none", "--test", command)
	if !strings.Contains(out, "test command: "+command+" (from --test)") {
		t.Errorf("init does not say the command:\n%s", out)
	}
	if said, code := r.sh(nil, ".berimbau/checks/tests"); code != 3 || !strings.Contains(said, "ran-it") {
		t.Errorf("the check said %q, exit %d; want ran-it and 3", said, code)
	}

	r = newRepo(t)
	r.ok("init", "--runner", "none", "--test", "pwd")
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if said, code := r.sh([]string{"BERIMBAU_WORKSPACE=" + ws}, ".berimbau/checks/tests"); code != 0 || said != ws+"\n" {
		t.Errorf("the check said %q, exit %d; want the workspace %s", said, code, ws)
	}
}

func TestInitRunnerNoneWithoutTestOnlyEchoes(t *testing.T) {
	r := newRepo(t)
	r.put("go.mod", "module x\n")
	out := r.ok("init", "--runner", "none")
	if !strings.Contains(out, "not run (runner none") || !strings.Contains(out, "pass --test") {
		t.Errorf("init does not say the check only echoes:\n%s", out)
	}
	if check := r.read(".berimbau/checks/tests"); strings.Contains(check, "go test") {
		t.Errorf("runner none detects no test command:\n%s", check)
	}
	if said, code := r.sh(nil, ".berimbau/checks/tests"); code != 0 {
		t.Errorf("the check: exit %d, %q", code, said)
	}
}

func TestInitBlankTest(t *testing.T) {
	for runner, want := range map[string]string{
		"none":   "tests: nothing to test in this example",
		"claude": "\n(\ngo test ./...\n) 2>&1\n",
	} {
		t.Run(runner, func(t *testing.T) {
			r := newRepo(t)
			r.put("go.mod", "module x\n")
			out := r.ok("init", "--runner", runner, "--test", "  ")
			if check := r.read(".berimbau/checks/tests"); !strings.Contains(check, want) || strings.Contains(out, "from --test") {
				t.Errorf("a blank --test counted as given:\n%s\n%s", out, check)
			}
			if said, code := r.sh(nil, "-n", ".berimbau/checks/tests"); code != 0 {
				t.Errorf("sh -n: exit %d, %q", code, said)
			}
		})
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
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"BERIMBAU_WORKSPACE=" + ws}, "ran in workspace"},
		{nil, "ran in project"},
	} {
		if out, code := r.sh(c.env, ".berimbau/checks/tests"); code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("env %v: %q, %d; want %q", c.env, out, code, c.want)
		}
	}
	r.put("scripts/test", "#!/bin/sh\necho boom\nexit 3\n")
	if out, code := r.sh(nil, ".berimbau/checks/tests"); code == 0 || !strings.Contains(out, "boom") || !strings.Contains(out, "run `sh .berimbau/checks/tests`") {
		t.Errorf("failing tests: %q, %d", out, code)
	}
}

func TestInitEvidenceOptional(t *testing.T) {
	evidence := func(r *repo) map[string]map[string]any {
		b, err := board.Load(r.root)
		if err != nil {
			r.t.Fatalf("the board does not load: %v\n%s", err, r.read(".berimbau/board.toml"))
		}
		got := map[string]map[string]any{}
		for _, s := range b.Steps {
			for _, c := range s.Exit {
				if c.Check == "evidence" {
					got[s.ID] = c.Params
				}
			}
		}
		return got
	}
	for _, flow := range []string{"local", "github"} {
		t.Run(flow, func(t *testing.T) {
			r := newRepo(t)
			r.ok("init", "--platform", flow)
			if got := evidence(r); len(got) != 0 {
				t.Errorf("evidence without the flags: %v", got)
			}
			text := r.read(".berimbau/board.toml")
			if n := strings.Count(text, `# { check = "evidence"`); n != 2 {
				t.Fatalf("%d commented entries, want 2", n)
			}
			r.put(".berimbau/board.toml", strings.ReplaceAll(text, `# { check = "evidence"`, `{ check = "evidence"`))
			if got := evidence(r); len(got) != 2 || got["build"] == nil || got["review"] == nil {
				t.Errorf("uncommented: %v", got)
			}

			r = newRepo(t)
			command := `sh e2e "a b" 'c' \d`
			r.ok("init", "--platform", flow, "--evidence", command, "--evidence-paths", "src web")
			got := evidence(r)
			if len(got) != 2 {
				t.Fatalf("evidence in %v, want build and review", got)
			}
			for _, step := range []string{"build", "review"} {
				if got[step]["command"] != command || got[step]["paths"] != "src web" {
					t.Errorf("%s params %v", step, got[step])
				}
			}
		})
	}
}

func TestInitEvidenceCheck(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--platform", "local", "--test", "true")
	r.put("src/old", "old")
	r.commit("board")
	r.git("switch", "-q", "-c", "card/x")

	command := `test "a\\b" != 'x' && grep -q "ok" src/a`
	quoted := `sh .berimbau/bin/evidence 'test "a\\b" != '\''x'\'' && grep -q "ok" src/a'`
	params := func(p map[string]any) []string {
		var b bytes.Buffer
		if err := toml.NewEncoder(&b).Encode(p); err != nil { // as the engine writes it
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "params.toml")
		write(t, file, b.String(), 0o644)
		return []string{"BERIMBAU_PARAMS=" + file}
	}
	env := params(map[string]any{"command": command, "paths": "src lib"})
	check := func(name string, status int, says ...string) {
		t.Helper()
		out, code := r.sh(env, ".berimbau/checks/evidence")
		if code != status {
			t.Errorf("%s: exit %d, want %d\n%s", name, code, status, out)
		}
		for _, s := range says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: output lacks %q:\n%s", name, s, out)
			}
		}
	}
	mtime := func(name string, at time.Time) {
		t.Helper()
		if err := os.Chtimes(filepath.Join(r.root, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)

	r.put("docs/x", "not covered")
	check("no covered change", 0)
	r.put("src/untracked", "u")
	check("untracked", 1, "src/untracked", quoted)
	os.Remove(filepath.Join(r.root, "src/untracked"))
	r.put("src/old", "edited")
	check("unstaged", 1, "src/old", quoted)
	r.git("checkout", "--", "src/old")

	r.put("src/a", "bad")
	r.commit("a")
	check("committed, no report", 1, "no evidence run", quoted)
	if _, code := r.sh(nil, ".berimbau/bin/evidence", command); code == 0 {
		t.Error("bin/evidence did not exit with the command's status")
	}
	check("failed run", 1, "the last evidence run failed", quoted)

	r.put("src/a", "ok")
	mtime("src/a", past)
	if out, code := r.sh(nil, ".berimbau/bin/evidence", command); code != 0 || !strings.HasPrefix(out, "OK evidence\ncommand: "+command+"\n") {
		t.Fatalf("bin/evidence: %d %q", code, out)
	}
	check("OK run", 0)
	mtime("src/a", future)
	check("touched after the run", 1, "changed after the evidence run", "src/a", quoted)
	mtime("src/a", past)
	if _, code := r.sh(nil, ".berimbau/bin/evidence", "true"); code != 0 {
		t.Fatal("bin/evidence true failed")
	}
	check("another command", 1, "another command", quoted)

	env = params(map[string]any{"paths": "src"})
	check("no command", 1, "no `command` param", ".berimbau/board.toml", "berimbau update --yes")
	env = params(map[string]any{"command": "true"})
	check("no paths", 1, "no `paths` param", ".berimbau/board.toml")
}

// bareOrigin gives the repository a local bare origin holding main.
func (r *repo) bareOrigin() string {
	r.t.Helper()
	bare := filepath.Join(r.t.TempDir(), "origin.git")
	r.git("init", "-q", "--bare", "-b", "main", bare)
	r.git("remote", "add", "origin", bare)
	r.git("push", "-q", "origin", "main")
	return bare
}

func TestInitCheckMessages(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--test", "test ! -f bad")
	r.put("x", "0\n")
	r.commit("board")
	bare := r.bareOrigin()
	r.git("switch", "-q", "-c", "card/x")
	r.put("x", "card\n")
	r.commit("card")
	onMain := func(file, text string) {
		r.git("switch", "-q", "main")
		r.put(file, text)
		r.commit("sibling")
		r.git("push", "-q", "origin", "main")
		r.git("switch", "-q", "card/x")
	}
	merged := func(name string, status int, says ...string) {
		t.Helper()
		out, code := r.sh(nil, ".berimbau/checks/merged-tests")
		if code != status {
			t.Errorf("%s: exit %d, want %d\n%s", name, code, status, out)
		}
		for _, s := range says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: output lacks %q:\n%s", name, s, out)
			}
		}
	}
	fix := []string{"git fetch origin main; git merge --no-edit origin/main", "git push"}
	stateGH(t)
	merged("main already in", 0)
	onMain("bad", "")
	merged("fails merged", 1, append(fix, "tests fail with origin/main merged")...)
	onMain("x", "sibling\n")
	merged("conflict", 1, append(fix, "conflicts with main", "x\n")...)
	r.git("remote", "set-url", "origin", bare+"-gone")
	merged("no fetch", 1, append(fix, "could not fetch")...)
	if left := r.git("worktree", "list"); strings.Count(left, "\n") != 1 {
		t.Errorf("merged-tests left a worktree:\n%s", left)
	}
	head := strings.TrimSpace(r.git("rev-parse", "HEAD"))
	create := "gh pr create --base main"
	for _, c := range []struct {
		name, state, oid, body string
		status                 int
		says                   []string
	}{
		{"no PR", "", "", "", 1, []string{"no pull requests found", "git push", "berimbau report c1 --pr-body | " + create}},
		{"closed", "CLOSED", head, "# Report", 1, []string{"PR is CLOSED", create}},
		{"wrong head", "OPEN", "abc", "# Report", 1, []string{"is not local HEAD", "run: git push"}},
		{"wrong body", "OPEN", head, "hello", 1, []string{"berimbau report c1 --pr-body | gh pr edit --body-file -"}},
		{"matching", "OPEN", head, "# Report: x", 0, nil},
	} {
		out, code := r.sh([]string{"BERIMBAU_CARD_ID=c1", "STATE=" + c.state, "OID=" + c.oid, "BODY=" + c.body}, ".berimbau/checks/pr-synced")
		if code != c.status {
			t.Errorf("%s: exit %d, want %d\n%s", c.name, code, c.status, out)
		}
		for _, s := range c.says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: output lacks %q:\n%s", c.name, s, out)
			}
		}
	}
}

// stateGH puts on PATH a gh that answers from STATE, OID and BODY; with no STATE it fails.
func stateGH(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	write(t, filepath.Join(bin, "gh"), `#!/bin/sh
case "$*" in
*headRefOid*) if [ -z "$STATE" ]; then echo 'no pull requests found' >&2; exit 1; fi; echo "$STATE $OID" ;;
*body*) echo "$BODY" ;;
esac
`, 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// TestInitChecksLanded: init's github checks exit 77 only for a merged pull request whose
// head is the local HEAD or, for merged-tests, behind it.
func TestInitChecksLanded(t *testing.T) {
	stateGH(t)
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--test", "true")
	r.put("x", "0\n")
	r.commit("board")
	r.bareOrigin()
	rev := func() string { return strings.TrimSpace(r.git("rev-parse", "HEAD")) }
	r.git("switch", "-q", "-c", "other")
	r.put("y", "diverged\n")
	r.commit("diverged")
	diverged := rev()
	r.git("switch", "-q", "-c", "card/x", "main")
	r.put("x", "card\n")
	r.commit("card")
	pushed := rev()
	r.put("x", "more\n")
	r.commit("never pushed")
	head := rev()
	for _, c := range []struct {
		name, state, oid     string
		prSynced, mergedTest int
		count                string // merged-tests' count of commits the merge lacks
	}{
		{"merged at HEAD", "MERGED", head, 77, 77, "0"},
		{"merged behind HEAD", "MERGED", pushed, 1, 77, "1"},
		{"merged, diverged", "MERGED", diverged, 1, 0, ""},
		{"merged, unknown oid", "MERGED", strings.Repeat("a", 40), 1, 0, ""},
		{"open", "OPEN", pushed, 1, 0, ""},
		{"closed", "CLOSED", head, 1, 0, ""},
		{"gh fails", "", "", 1, 0, ""},
	} {
		env := []string{"BERIMBAU_CARD_ID=c1", "STATE=" + c.state, "OID=" + c.oid, "BODY=# Report"}
		if out, code := r.sh(env, ".berimbau/checks/pr-synced"); code != c.prSynced {
			t.Errorf("%s: pr-synced exit %d, want %d\n%s", c.name, code, c.prSynced, out)
		}
		out, code := r.sh(env, ".berimbau/checks/merged-tests")
		if code != c.mergedTest {
			t.Errorf("%s: merged-tests exit %d, want %d\n%s", c.name, code, c.mergedTest, out)
		}
		if c.count != "" && !strings.Contains(out, "does not contain: "+c.count) {
			t.Errorf("%s: merged-tests output lacks the count %s:\n%s", c.name, c.count, out)
		}
	}
}

// TestMergedPRAtReviewEndsDone runs init's github checks against a fake gh: the card waits
// at review on a check that says 75, a person merges, and ticks alone end it.
func TestMergedPRAtReviewEndsDone(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--test", "true")
	bin, dir := t.TempDir(), t.TempDir()
	pr, green := filepath.Join(dir, "pr"), filepath.Join(dir, "green")
	write(t, filepath.Join(bin, "gh"), "#!/bin/sh\ncat "+pr+"\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	write(t, filepath.Join(r.root, ".berimbau/board.toml"),
		"[[step]]\nid = \"review\"\nexit = [{ check = \"ok\" }, { check = \"ci\" }, { check = \"merged-tests\" }, { check = \"pr-synced\" }]\n", 0o644)
	write(t, filepath.Join(r.root, ".berimbau/checks/ok"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(r.root, ".berimbau/checks/ci"), "#!/bin/sh\n[ -f "+green+" ] || exit 75\n", 0o755)
	r.publish()
	head := strings.TrimSpace(r.git("rev-parse", "HEAD"))
	write(t, pr, "OPEN "+head+"\n", 0o644)
	var c struct{ ID, Status, Step string }
	decode := func(out string) {
		t.Helper()
		if err := json.Unmarshal([]byte(out), &c); err != nil {
			t.Fatal(err)
		}
	}
	decode(r.ok("add", "merged while ci runs", "--json"))
	id := c.ID
	r.ok("tick")
	decode(r.ok("card", id, "--json"))
	if c.Status == "done" || c.Step != "review" {
		t.Fatalf("with the pull request open the card is %s at %s", c.Status, c.Step)
	}
	write(t, pr, "MERGED "+head+"\n", 0o644)
	write(t, green, "", 0o644)
	for end := time.Now().Add(20 * time.Second); c.Status != "done"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the card is %s at %s, want done", c.Status, c.Step)
		}
		r.ok("tick")
		decode(r.ok("card", id, "--json"))
	}
	if out := r.ok("card", id); !strings.Contains(out, "ended by a landed check: check merged-tests") {
		t.Errorf("card does not say how it ended:\n%s", out)
	}
	if out := r.ok("report", id); !strings.Contains(out, "- ended by a landed check: check merged-tests") {
		t.Errorf("report does not say how it ended:\n%s", out)
	}
}

func TestInitWorkspaceHook(t *testing.T) {
	for _, flow := range []string{"local", "github"} {
		t.Run(flow, func(t *testing.T) {
			r := newRepo(t)
			r.ok("init", "--platform", flow, "--runner", "none")
			r.commit("board")
			r.bareOrigin()
			// origin moves ahead of the local base: only the github board starts there.
			r.git("switch", "-q", "-c", "other")
			r.put("sibling", "s")
			r.commit("sibling")
			r.git("push", "-q", "origin", "other:main")
			trees := t.TempDir()
			hook := func(args ...string) (string, int) {
				return r.sh([]string{"BERIMBAU_TREES=" + trees}, append([]string{".berimbau/workspace"}, args...)...)
			}
			first, code := hook("prepare", "01abc")
			dir := strings.TrimSpace(first)
			if code != 0 || dir != filepath.Join(trees, "01abc") {
				t.Fatalf("prepare: %d %q", code, first)
			}
			if _, err := os.Stat(filepath.Join(dir, "sibling")); (err == nil) != (flow == "github") {
				t.Errorf("%s: the worktree has origin's commit: %v", flow, err == nil)
			}
			if again, code := hook("prepare", "01abc"); code != 0 || again != first {
				t.Errorf("second prepare: %d %q, want %q", code, again, first)
			}
			r.git("-C", dir, "switch", "-q", "-c", "card/01abc")
			if out, code := hook("release", "01abc"); code != 0 {
				t.Fatalf("release: %d %s", code, out)
			}
			if _, err := os.Stat(dir); err == nil {
				t.Error("release kept the worktree")
			}
			r.git("rev-parse", "--verify", "card/01abc")
			for _, bad := range []string{"../x", "A", "a b"} {
				if out, code := hook("prepare", bad); code == 0 || !strings.Contains(out, "bad card id") {
					t.Errorf("prepare %q: %d %q", bad, code, out)
				}
			}
		})
	}
}

// With no BERIMBAU_TREES a card's worktree goes under the machine state dir, named after
// the repository, never beside it: berimbau's own board once filled ~/Documents that way.
func TestInitWorkspaceTreesDefaultToTheStateDir(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--platform", "local", "--runner", "none")
	r.commit("board")
	state := t.TempDir()
	out, code := r.sh([]string{"BERIMBAU_TREES=", "XDG_STATE_HOME=" + state}, ".berimbau/workspace", "prepare", "01abc")
	want := filepath.Join(state, "berimbau", "trees", filepath.Base(r.root), "01abc")
	if code != 0 || strings.TrimSpace(out) != want {
		t.Fatalf("prepare: exit %d, tree at %q, want %s", code, strings.TrimSpace(out), want)
	}
	if _, err := os.Stat(r.root + "-cards"); err == nil {
		t.Errorf("%s-cards exists beside the repository", r.root)
	}
}

// berimbau's own board runs the workspace hook init gives every project, so a fix to one is
// a fix to both: twice a fix to berimbau's own copy never reached the template (#87, 9ee828d).
func TestBerimbausWorkspaceHookIsTheTemplate(t *testing.T) {
	own, err := os.ReadFile(filepath.Join("..", "..", ".berimbau", "workspace"))
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	r.ok("init", "--platform", "github", "--runner", "none")
	if got := r.read(".berimbau/workspace"); got != string(own) {
		t.Fatal(".berimbau/workspace differs from what init writes for a GitHub project on main: change internal/cli/initfiles/shared/all/workspace and copy what init writes, never one alone")
	}
}

func TestInitRefuses(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	before := r.read(".berimbau/board.toml")
	r.put(".berimbau/board.toml", before+"# mine\n")
	if err := os.MkdirAll(filepath.Join(r.root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{r.root, filepath.Join(r.root, "src")} {
		t.Chdir(dir)
		for _, args := range [][]string{{"init"}, {"init", "--platform", "github"}} {
			if out, errOut, code := r.run(args...); code != 1 || out != "" || !strings.Contains(errOut, "already has a .berimbau/") {
				t.Errorf("%v in %s: exit %d, %q, %q", args, dir, code, out, errOut)
			}
		}
	}
	if r.read(".berimbau/board.toml") != before+"# mine\n" {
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
	for _, args := range [][]string{
		{"init", "--runner", "gpt"}, {"init", "extra"}, {"init", "--json"},
		{"init", "--platform", "minimal"}, {"init", "--platform", "x"}, {"init", "--platform", "GitHub"},
		{"init", "--platform", "simples"}, {"init", "--platform", "completo"},
		{"init", "--flow", "local"}, {"init", "--flow=github"}, {"init", "--runner", "x"},
		{"init", "--evidence", "true"}, {"init", "--evidence-paths", "src"},
		{"init", "--test", "a\nb"}, {"init", "--evidence", "a\nb", "--evidence-paths", "src"},
		{"init", "--evidence", "true", "--evidence-paths", "a\nb"},
	} {
		if code := run(args...); code != 1 || !strings.Contains(errb.String(), "usage: berimbau init [--platform local|github]") {
			t.Errorf("%q: exit %d, %q", args, code, errb.String())
		}
	}
	for _, p := range []string{filepath.Join(dir, ".berimbau"), filepath.Join(dir, ".gitignore"), os.Getenv("BERIMBAU_CONFIG")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("a refused init wrote %s", p)
		}
	}
}

func TestInitIdentityAdvice(t *testing.T) {
	const (
		advice  = "first, say who you are: "
		promise = "will be taken from gh"
		written = "; edit that line to change it"
	)
	line := "identity = \"" + localUser(t) + "\"\n"
	// run runs init with that config.toml, nil for none, and gh, "" for none.
	run := func(t *testing.T, before *string, gh string) (r *repo, out, file, after string, asked bool) {
		t.Helper()
		r = newRepo(t)
		file = os.Getenv("BERIMBAU_CONFIG")
		if before == nil {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, file, *before, 0o644)
		}
		log := filepath.Join(t.TempDir(), "gh.log")
		t.Setenv("GH_LOG", log)
		if gh != "" {
			gh = "echo \"$@\" >> \"$GH_LOG\"\n" + gh
		}
		fakeGH(t, gh)
		out = r.ok("init", "--runner", "none", "--platform", "local")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(log)
		return r, out, file, string(data), err == nil
	}
	none := "machine = \"laptop\"\n"
	says := func(file string) string {
		return strings.TrimSuffix(line, "\n") + " written to " + file + written + " (berimbau help config)\n"
	}
	for _, c := range []struct{ name, gh string }{
		{"gh not installed", ""},
		{"gh not logged in", "exit 1\n"},
		{"gh prints nothing", "exit 0\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, out, file, after, _ := run(t, &none, c.gh)
			if !strings.Contains(out, says(file)) || strings.Contains(out, promise) || strings.Contains(out, advice) {
				t.Errorf("want the written line naming %s:\n%s", file, out)
			}
			if after != line+none {
				t.Errorf("config %q, want %q", after, line+none)
			}
		})
	}
	t.Run("no config file", func(t *testing.T) {
		_, out, file, after, _ := run(t, nil, "")
		if !strings.Contains(out, says(file)) || !strings.Contains(out, "wrote "+file) {
			t.Errorf("output:\n%s", out)
		}
		if !strings.Contains(after, "\nauto_take = false\n"+line) || strings.Contains(after, "# identity") {
			t.Errorf("config:\n%s", after)
		}
	})
	t.Run("a config with a store table", func(t *testing.T) {
		before := "# mine\nauto_take = true\n\n[store]\nkind = \"file\"\n"
		_, out, _, after, _ := run(t, &before, "")
		if after != line+before {
			t.Errorf("config %q, want %q", after, line+before)
		}
		if strings.Contains(out, "was not changed") || !strings.Contains(out, "auto-take is on") {
			t.Errorf("output:\n%s", out)
		}
	})
	for _, c := range []struct{ name, config, gh string }{
		{"gh logged in", none, "echo ana\n"},
		{"an ai-memory store", "[store]\nkind = \"ai-memory\"\n", ""},
		{"a config that does not parse", "machine = = \n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, out, _, after, _ := run(t, &c.config, c.gh)
			want, not := advice, promise
			if c.gh != "" {
				want, not = promise, advice
			}
			if !strings.Contains(out, want) || strings.Contains(out, not) || strings.Contains(out, written) {
				t.Errorf("want %q:\n%s", want, out)
			}
			if after != c.config {
				t.Errorf("init changed the config: %q", after)
			}
		})
	}
	// Neither gh nor a second line can fill a key that is there: the advice is to edit it.
	for name, gh := range map[string]string{"an empty identity": "", "an empty identity, gh logged in": "echo ana\n"} {
		t.Run(name, func(t *testing.T) {
			before := "identity = \"\"\n"
			_, out, file, after, _ := run(t, &before, gh)
			if !strings.Contains(out, "identity is empty in "+file+"; set that line to") ||
				strings.Contains(out, promise) || strings.Contains(out, written) || strings.Contains(out, "needs the line") {
				t.Errorf("want the advice to edit the line:\n%s", out)
			}
			if after != before {
				t.Errorf("init changed the config: %q", after)
			}
		})
	}
	t.Run("identity in the config", func(t *testing.T) {
		before := "identity = \"github:ana\"\n" + none
		_, out, _, after, asked := run(t, &before, "echo ana\n")
		if strings.Contains(out, promise) || strings.Contains(out, advice) || strings.Contains(out, written) || asked {
			t.Errorf("gh asked=%v, want no message and no call:\n%s", asked, out)
		}
		if after != before {
			t.Errorf("init changed the config: %q", after)
		}
	})
	t.Run("again after removing the board", func(t *testing.T) {
		r, _, file, _, _ := run(t, &none, "")
		if err := os.RemoveAll(filepath.Join(r.root, ".berimbau")); err != nil {
			t.Fatal(err)
		}
		r.ok("init", "--runner", "none", "--platform", "local")
		if data, err := os.ReadFile(file); err != nil || string(data) != line+none {
			t.Errorf("config %q, %v, want one identity line", data, err)
		}
	})
}

// A config init cannot write does not fail init, whose board is written by then: it
// says what line is missing, and claims none was written.
func TestInitConfigThatCannotBeWritten(t *testing.T) {
	r := newRepo(t)
	file := os.Getenv("BERIMBAU_CONFIG")
	before := "machine = \"laptop\"\n"
	// The directory of config.toml takes boards.toml, so the read-only one is where a
	// symlinked config.toml lives, as in a read-only store of dotfiles.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config.toml"), before, 0o644)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "config.toml"), file); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if f, err := os.CreateTemp(dir, "probe"); err == nil {
		f.Close()
		t.Skip("a read-only directory is writable to this user")
	}
	fakeGH(t, "")
	localUser(t)
	out := r.ok("init", "--runner", "none", "--platform", "local")
	for _, want := range []string{"could not be written: ", "first, say who you are: ", "exists and was not changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "; edit that line to change it") {
		t.Errorf("init claims a line it did not write:\n%s", out)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != before {
		t.Errorf("config %q, %v", data, err)
	}
}

// localUser is the identity init writes for the OS user of this test.
func localUser(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("no OS user: ", err)
	}
	id := config.LocalIdentity(u.Username)
	if id == "" {
		t.Skipf("no identity from the OS user %q", u.Username)
	}
	return id
}

func TestInitWithoutGHThenAdd(t *testing.T) {
	r := newRepo(t)
	if err := os.Remove(os.Getenv("BERIMBAU_CONFIG")); err != nil {
		t.Fatal(err)
	}
	fakeGH(t, "")
	want := localUser(t)
	r.ok("init", "--runner", "none", "--platform", "local")
	r.commit("board")
	r.ok("update", "--yes")
	var c struct {
		ID     string
		Events []struct {
			Kind  string
			Actor struct{ ID string }
		}
	}
	if err := json.Unmarshal([]byte(r.ok("add", "a", "--json")), &c); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(r.ok("card", c.ID, "--json")), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Events) == 0 {
		t.Fatal("the card has no events")
	}
	for _, e := range c.Events {
		if e.Actor.ID != want {
			t.Errorf("event %s by %q, want %q", e.Kind, e.Actor.ID, want)
		}
	}
}

func TestInitNextSaysBoardIsYours(t *testing.T) {
	for _, platform := range []string{"local", "github"} {
		for _, runner := range []string{"claude", "none"} {
			t.Run(platform+" "+runner, func(t *testing.T) {
				r := newRepo(t)
				out := r.ok("init", "--platform", platform, "--runner", runner, "--test", "true")
				lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
				var found []int
				next := -1
				for i, l := range lines {
					if strings.TrimSpace(l) == "next:" {
						next = i
					}
					if strings.HasPrefix(strings.TrimSpace(l), "the board is yours:") {
						found = append(found, i)
					}
				}
				if len(found) != 1 || next < 0 || found[0] != len(lines)-1 || found[0] < next {
					t.Fatalf("want one 'the board is yours:' line, last and after next:, got lines %v:\n%s", found, out)
				}
				for _, want := range []string{".berimbau/board.toml", ".berimbau/agents/", "`berimbau update --yes`", "berimbau help flow"} {
					if !strings.Contains(lines[found[0]], want) {
						t.Errorf("the line lacks %q: %s", want, lines[found[0]])
					}
				}
			})
		}
	}
}

func TestInitSaysWhatItDidToGitignore(t *testing.T) {
	const (
		both  = ".berimbau/runs/\n.berimbau/store/\n"
		added = "added .berimbau/runs/ and .berimbau/store/ to .gitignore."
	)
	file := func(s string) *string { return &s }
	for _, c := range []struct {
		name   string
		before *string // nil: no .gitignore
		line   string
		after  string
	}{
		{"no file", nil, "created .gitignore with .berimbau/runs/ and .berimbau/store/.", both},
		{"other lines, no final newline", file("node_modules/\n*.log"), added, "node_modules/\n*.log\n" + both},
		{"empty file", file(""), added, both},
		{"has one", file("node_modules/\n.berimbau/runs/"), "added .berimbau/store/ to .gitignore.", "node_modules/\n" + both},
		{"has both", file(".berimbau/store/\n.berimbau/runs/"),
			".gitignore already ignores .berimbau/runs/ and .berimbau/store/: not changed.", ".berimbau/store/\n.berimbau/runs/"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			if c.before != nil {
				write(t, filepath.Join(r.root, ".gitignore"), *c.before, 0o644)
			}
			out := r.ok("init", "--runner", "none")
			if !strings.Contains(out, "\n"+c.line+"\n") {
				t.Errorf("want the line %q:\n%s", c.line, out)
			}
			if got := r.read(".gitignore"); got != c.after {
				t.Errorf(".gitignore = %q, want %q", got, c.after)
			}
		})
	}
}

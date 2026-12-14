package cli_test

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/cli"
)

// secondary is a bare repository whose default branch is branch, with one file named
// for it, and a work tree that pushes to it.
func secondary(t *testing.T, name, branch string) (bare string, work *repo) {
	t.Helper()
	dir := t.TempDir()
	bare, work = filepath.Join(dir, name+".git"), &repo{t: t, root: filepath.Join(dir, "work")}
	if err := os.Mkdir(work.root, 0o755); err != nil {
		t.Fatal(err)
	}
	work.git("init", "-q", "-b", branch)
	work.put("in-"+name, name)
	work.commit("start")
	work.git("clone", "-q", "--bare", work.root, bare)
	work.git("remote", "add", "origin", bare)
	return bare, work
}

// hubWith is a hub initialised on platform with the secondaries core and web, whose
// tests look for their own file.
func hubWith(t *testing.T, platform string) (r *repo, state, trees string) {
	t.Helper()
	r = newRepo(t)
	core, _ := secondary(t, "core", "trunk")
	web, _ := secondary(t, "web", "main")
	r.ok("init", "--platform", platform, "--runner", "none",
		"--test", "echo hub > marker-hub",
		"--repo", "core="+core, "--repo-test", "core=test -f in-core && echo core > marker-core",
		"--repo", "web="+web, "--repo-test", "web=test -f in-web && echo web > marker-web")
	r.commit("board")
	return r, t.TempDir(), t.TempDir()
}

// cardTree runs the hub's workspace hook for card in the repository name.
func (r *repo) cardTree(state, trees, verb, card, name, remote string) (string, int) {
	r.t.Helper()
	env := []string{"XDG_STATE_HOME=" + state, "BERIMBAU_TREES=" + trees}
	if name != "" {
		env = append(env, "BERIMBAU_REPO="+name)
	}
	if remote != "" {
		env = append(env, "BERIMBAU_REPO_REMOTE="+remote)
	}
	return r.sh(env, ".berimbau/workspace", verb, card)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func loadRepos(t *testing.T, root string) board.Repos {
	t.Helper()
	b, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return b.Repos
}

func TestInitRepos(t *testing.T) {
	r, _, _ := hubWith(t, "local")
	got := loadRepos(t, r.root)
	hub := got.Default
	if len(got.ByName) != 3 || got.ByName[hub].Remote != "" || got.ByName[hub].Test != "echo hub > marker-hub" ||
		got.ByName["core"].Test != "test -f in-core && echo core > marker-core" || !strings.HasSuffix(got.ByName["web"].Remote, "web.git") {
		t.Fatalf("[repos] = %+v", got)
	}

	for name, args := range map[string][]string{
		"no test":    {"--repo", "core=u"},
		"no repo":    {"--repo-test", "core=t"},
		"twice":      {"--repo", "core=u", "--repo", "core=v", "--repo-test", "core=t"},
		"bad name":   {"--repo", "Core=u", "--repo-test", "Core=t"},
		"no equals":  {"--repo", "core", "--repo-test", "core=t"},
		"hub's name": {"--repo", "hub=u", "--repo-test", "hub=t"},
		"dashed":     {"--repo", "core=-x", "--repo-test", "core=t"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			if name == "hub's name" {
				// A directory that is no repository name makes the hub "hub".
				r.root = filepath.Join(r.root, "My Project")
				r.put("x", "x")
				t.Chdir(r.root)
			}
			_, errOut, code := r.run(append([]string{"init", "--platform", "local", "--runner", "none"}, args...)...)
			if code == 0 {
				t.Errorf("init %q succeeded", args)
			}
			if _, err := os.Stat(filepath.Join(r.root, ".berimbau")); err == nil {
				t.Errorf("init %q wrote .berimbau/: %s", args, errOut)
			}
		})
	}
}

func TestInitGuideAsksForRepos(t *testing.T) {
	for answers, want := range map[string]int{
		"local\nnone\ntrue\ncore\nu\nmake a\nweb\nv\nmake b\n\n": 3,
		"local\nnone\ntrue\n\n":                                  0,
	} {
		r := newRepo(t)
		var out strings.Builder
		if err := cli.GuideBoard(bufio.NewReader(strings.NewReader(answers)), &out, r.root); err != nil {
			t.Fatalf("%q: %v\n%s", answers, err, out.String())
		}
		if got := loadRepos(t, r.root); len(got.ByName) != want {
			t.Errorf("%q: [repos] = %+v, want %d entries", answers, got, want)
		}
	}
}

// add publishes nothing: it creates a card and returns its id.
func (r *repo) add(args ...string) string {
	r.t.Helper()
	var c struct{ ID string }
	out := r.ok(append([]string{"add", "--no-take", "--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), &c); err != nil || c.ID == "" {
		r.t.Fatalf("add: %v\n%s", err, out)
	}
	return c.ID
}

func TestAddRepo(t *testing.T) {
	r, _, _ := hubWith(t, "local")
	r.publish()
	id := r.add("--repo", "core", "x")
	_, errOut, code := r.run("add", "--repo", "nope", "y")
	if code == 0 || !strings.Contains(errOut, `repository "nope" is not in board.toml`) {
		t.Errorf("add --repo nope: %d %s", code, errOut)
	}
	if out := r.ok("status", "--json"); strings.Count(out, `"id"`) != 1 || !strings.Contains(out, `"repo": "core"`) {
		t.Errorf("status --json:\n%s", out)
	}
	if _, _, code := r.run("take", "--repo", "core", id); code == 0 {
		t.Error("take accepted --repo")
	}
}

func TestStatusShowsRepo(t *testing.T) {
	r, _, _ := hubWith(t, "local")
	r.publish()
	r.add("--repo", "web", "a title")
	if out := r.ok("status"); !regexp.MustCompile(`\bweb +a title`).MatchString(out) {
		t.Errorf("status does not show the repository:\n%s", out)
	}
	// One entry: nothing shows it.
	text := r.read(".berimbau/board.toml")
	text = regexp.MustCompile(`(?m)^(core|web) = .*\n`).ReplaceAllString(text, "")
	r.put(".berimbau/board.toml", text)
	if out := r.ok("status"); regexp.MustCompile(`\bweb +a title`).MatchString(out) {
		t.Errorf("status shows a repository on a one-entry board:\n%s", out)
	}
	if out := r.ok("status", "--json"); strings.Contains(out, `"repo"`) {
		t.Errorf("status --json has repo:\n%s", out)
	}
}

func TestInitReposCardsRunTheirOwnTests(t *testing.T) {
	r, state, trees := hubWith(t, "local")
	repos := loadRepos(t, r.root)
	check := func(card, name, test string) (string, string, int) {
		t.Helper()
		out, code := r.cardTree(state, trees, "prepare", card, name, repos.ByName[name].Remote)
		if code != 0 {
			t.Fatalf("prepare %s: %d %s", name, code, out)
		}
		dir := lastLine(out)
		out, code = r.sh([]string{"BERIMBAU_WORKSPACE=" + dir, "BERIMBAU_REPO_TEST=" + test}, filepath.Join(dir, ".berimbau", "checks", "tests"))
		return dir, out, code
	}
	for card, name := range map[string]string{"01a": repos.Default, "01b": "core", "01c": "web"} {
		dir, out, code := check(card, name, repos.ByName[name].Test)
		if code != 0 {
			t.Fatalf("%s tests: %d %s", name, code, out)
		}
		for _, other := range []string{"hub", "core", "web"} {
			_, err := os.Stat(filepath.Join(dir, "marker-"+other))
			if mine := other == name || other == "hub" && name == repos.Default; (err == nil) != mine {
				t.Errorf("%s: marker-%s present: %v", name, other, err == nil)
			}
		}
	}
	if _, out, code := check("01d", "core", "false"); code != 1 || !strings.Contains(out, "tests failed (exit 1)") {
		t.Errorf("a failing test: %d %s", code, out)
	}
}

func TestWorkspaceHookClones(t *testing.T) {
	r, state, trees := hubWith(t, "local")
	r.publish()
	id := r.add("--repo", "core", "clone me")
	remote := loadRepos(t, r.root).ByName["core"].Remote
	clones := filepath.Join(state, "berimbau", "clones")
	if err := os.MkdirAll(filepath.Join(clones, "core-1.tmp.left"), 0o755); err != nil {
		t.Fatal(err) // what an interrupted clone leaves
	}

	out, code := r.cardTree(state, trees, "prepare", "01abc", "core", "/nowhere/at/all")
	if code == 0 {
		t.Fatalf("prepare with an unreachable remote: %s", out)
	}
	if got, _ := filepath.Glob(filepath.Join(clones, "core-*")); len(got) != 1 {
		t.Fatalf("a failed clone left %v", got)
	}

	first, code := r.cardTree(state, trees, "prepare", "01abc", "core", remote)
	dir := lastLine(first)
	if code != 0 || dir != filepath.Join(trees, "01abc") {
		t.Fatalf("prepare: %d %s", code, first)
	}
	if again, code := r.cardTree(state, trees, "prepare", "01abc", "core", remote); code != 0 || lastLine(again) != dir {
		t.Fatalf("second prepare: %d %s", code, again)
	}
	if got := r.git("-C", dir, "status", "--porcelain"); got != "" {
		t.Errorf("the worktree is not clean: %q", got)
	}
	r.git("-C", dir, "switch", "-q", "-c", "card/01abc")

	// As an agent of the card runs it: in the worktree, with the job's variables.
	t.Chdir(dir)
	t.Setenv("BERIMBAU_CONTRACT", "1")
	t.Setenv("BERIMBAU_PROJECT", r.root)
	t.Setenv("BERIMBAU_WORKSPACE", dir)
	if out := r.ok("report", id); !strings.Contains(out, "clone me") {
		t.Errorf("report in the worktree:\n%s", out)
	}
	t.Setenv("BERIMBAU_CONTRACT", "")
	t.Chdir(r.root)

	clone := strings.TrimSpace(r.git("-C", dir, "rev-parse", "--git-common-dir"))
	// The entry is gone from the board: release gets no remote.
	if out, code := r.cardTree(state, trees, "release", "01abc", "core", ""); code != 0 {
		t.Fatalf("release: %d %s", code, out)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("release kept the worktree")
	}
	r.git("--git-dir="+clone, "rev-parse", "--verify", "card/01abc")
	if out, err := exec.Command(gitProg, "-C", r.root, "rev-parse", "--verify", "-q", "card/01abc").Output(); err == nil {
		t.Errorf("the hub has the card's branch: %s", out)
	}

	own, work := secondary(t, "own", "main")
	work.put(".berimbau/board.toml", "")
	work.commit("a board of its own")
	work.git("push", "-q", "origin", "main")
	if out, code := r.cardTree(state, trees, "prepare", "01own", "own", own); code == 0 || !strings.Contains(out, "tracks a .berimbau/") {
		t.Errorf("a secondary with its own .berimbau/: %d %s", code, out)
	}
}

func TestMergedTestsUsesRepoBase(t *testing.T) {
	r, state, trees := hubWith(t, "github")
	bare, work := secondary(t, "lib", "trunk")
	out, code := r.cardTree(state, trees, "prepare", "01abc", "lib", bare)
	if code != 0 {
		t.Fatalf("prepare: %d %s", code, out)
	}
	dir := lastLine(out)
	r.git("-C", dir, "switch", "-q", "-c", "card/01abc")
	r.git("-C", dir, "commit", "-q", "--allow-empty", "-m", "the card's")
	work.put("sibling", "s")
	work.commit("sibling")
	work.git("push", "-q", "origin", "trunk")
	out, code = r.sh([]string{"BERIMBAU_WORKSPACE=" + dir, "BERIMBAU_REPO_REMOTE=" + bare, "BERIMBAU_REPO_TEST=test -f sibling"},
		".berimbau/checks/merged-tests")
	if code != 0 {
		t.Fatalf("merged-tests against the secondary's trunk: %d %s", code, out)
	}
}

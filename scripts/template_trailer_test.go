package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a throwaway git repository with a base commit on main.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.commit("base", "README.md")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = r.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes each path (with a counter, so every commit changes it) and commits them
// with message, which is the whole message.
func (r *repo) commit(message string, paths ...string) {
	r.t.Helper()
	for _, p := range paths {
		full := filepath.Join(r.dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			r.t.Fatal(err)
		}
		old, _ := os.ReadFile(full)
		if err := os.WriteFile(full, append(old, 'x'), 0o644); err != nil {
			r.t.Fatal(err)
		}
		r.git("add", p)
	}
	r.git("commit", "-q", "--allow-empty", "-m", message)
}

// check runs scripts/template-trailer in the repository and returns its output and exit code.
func (r *repo) check(args ...string) (string, int) {
	r.t.Helper()
	return r.checkEnv(nil, args...)
}

// checkEnv is check with extra environment variables (TEMPLATE_TRAILER_RULE_START=...).
func (r *repo) checkEnv(env []string, args ...string) (string, int) {
	r.t.Helper()
	script, err := filepath.Abs("template-trailer")
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	}
	r.t.Fatal(err)
	return "", -1
}

func (r *repo) branch() { r.git("switch", "-q", "-c", "work") }

func wantExit(t *testing.T, r *repo, want int, args ...string) string {
	t.Helper()
	out, code := r.check(args...)
	if code != want {
		t.Fatalf("exit %d, want %d:\n%s", code, want, out)
	}
	return out
}

// wantExitEnv is wantExit with the rule start set to rev.
func wantExitEnv(t *testing.T, r *repo, ruleStart string, want int, args ...string) string {
	t.Helper()
	out, code := r.checkEnv([]string{"TEMPLATE_TRAILER_RULE_START=" + ruleStart}, args...)
	if code != want {
		t.Fatalf("exit %d, want %d:\n%s", code, want, out)
	}
	return out
}

// mergedBoardCommit leaves main with a merge (--no-ff) of a branch whose one commit touches
// the board with message; it returns the base (main before the branch).
func mergedBoardCommit(r *repo, message string) string {
	base := r.git("rev-parse", "HEAD")
	r.branch()
	r.commit(message, ".berimbau/agents/builder.md")
	r.git("switch", "-q", "main")
	r.git("merge", "-q", "--no-ff", "-m", "Merge work", "work")
	return base
}

func TestTemplateTrailerReleaseSeesMergedBranch(t *testing.T) {
	r := newRepo(t)
	base := mergedBoardCommit(r, "fix(board): a lesson")
	short := r.git("rev-parse", "--short", "work")
	out := wantExitEnv(t, r, base, 1, "--release", base, "HEAD")
	for _, want := range []string{short, "fix(board): a lesson", ".berimbau/agents/builder.md"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	out = wantExit(t, r, 0, base, "HEAD")
	if !strings.Contains(out, "0 commits touch the board") {
		t.Errorf("PR mode output %q", out)
	}
}

func TestTemplateTrailerReleasePassesWithTrailer(t *testing.T) {
	r := newRepo(t)
	base := mergedBoardCommit(r, "fix(board): a lesson\n\nTemplate: ported")
	out := wantExitEnv(t, r, base, 0, "--release", base, "HEAD")
	if !strings.Contains(out, "1 commits touch the board") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerReleaseStartsAtRuleStart(t *testing.T) {
	r := newRepo(t)
	r.commit("fix(board): before the rule", ".berimbau/checks/tests")
	start := r.git("rev-parse", "HEAD")
	r.commit("docs: nothing of the board", "README.md")
	out := wantExitEnv(t, r, start, 0, "--release")
	if !strings.Contains(out, "0 commits") {
		t.Errorf("output %q", out)
	}
	r.commit("fix(board): after the rule", ".berimbau/checks/tests")
	out = wantExitEnv(t, r, start, 1, "--release")
	if !strings.Contains(out, "after the rule") || strings.Contains(out, "before the rule") {
		t.Errorf("output names the wrong commits:\n%s", out)
	}
}

func TestTemplateTrailerReleaseBaseLaterThanRuleStart(t *testing.T) {
	r := newRepo(t)
	start := r.git("rev-parse", "HEAD")
	r.commit("fix(board): early, no trailer", ".berimbau/checks/tests")
	r.commit("docs: the base", "README.md")
	base := r.git("rev-parse", "HEAD")
	r.commit("fix(board): late\n\nTemplate: ported", ".berimbau/agents/fixer.md")
	out := wantExitEnv(t, r, start, 0, "--release", base, "HEAD")
	if !strings.Contains(out, "1 commits touch the board") {
		t.Errorf("output %q", out)
	}
	// A base from before the rule start is raised to it.
	wantExitEnv(t, r, base, 0, "--release", start, "HEAD")
}

func TestTemplateTrailerReleaseDefaultBase(t *testing.T) {
	r := newRepo(t)
	r.commit("fix(board): before", ".berimbau/checks/tests")
	start := r.git("rev-parse", "HEAD")
	r.commit("fix(board): after", ".berimbau/checks/tests")
	out := wantExitEnv(t, r, start, 1, "--release")
	if !strings.Contains(out, "after") || strings.Contains(out, "before") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerReleaseIgnoresMergeCommits(t *testing.T) {
	r := newRepo(t)
	base := r.git("rev-parse", "HEAD")
	r.branch()
	r.commit("fix(board): on the branch\n\nTemplate: ported", ".berimbau/agents/builder.md")
	r.git("switch", "-q", "main")
	r.commit("fix(board): on main\n\nTemplate: ported", ".berimbau/checks/tests")
	// A merge of main into the branch does not blame the branch.
	r.git("switch", "-q", "work")
	r.git("merge", "-q", "--no-ff", "-m", "Merge main", "main")
	wantExitEnv(t, r, base, 0, "--release", base, "HEAD")
	// A merge whose resolution touches the board is not read; its parents' commits are.
	r.git("switch", "-q", "main")
	r.git("merge", "-q", "--no-ff", "--no-commit", "work")
	r.commit("Merge work, touching the board", ".berimbau/board.toml")
	if r.git("rev-list", "--min-parents=2", "-1", "HEAD") != r.git("rev-parse", "HEAD") {
		t.Fatal("the last commit is not a merge")
	}
	out := wantExitEnv(t, r, base, 0, "--release", base, "HEAD")
	if !strings.Contains(out, "2 commits touch the board") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerReleaseEmptyRange(t *testing.T) {
	r := newRepo(t)
	out := wantExitEnv(t, r, "HEAD", 0, "--release", "HEAD", "HEAD")
	if !strings.Contains(out, "0 commits") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerReleaseUnknownRef(t *testing.T) {
	r := newRepo(t)
	wantExitEnv(t, r, "HEAD", 2, "--release", "nope", "HEAD")
	wantExitEnv(t, r, "HEAD", 2, "--release", "HEAD", "nope")
}

func TestTemplateTrailerBadUsage(t *testing.T) {
	r := newRepo(t)
	wantExit(t, r, 2, "main", "--release")
	wantExit(t, r, 2, "main", "HEAD", "--release")
	wantExit(t, r, 2, "a", "b", "c")
	wantExit(t, r, 2, "--release", "a", "b", "c")
}

func TestReleaseCheckRunsTemplateTrailerRelease(t *testing.T) {
	data, err := os.ReadFile("release-check")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "template-trailer --release") {
		t.Error("release-check does not run scripts/template-trailer --release")
	}
}

func TestTemplateTrailerAcceptsPorted(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("fix(board): a lesson\n\nTemplate: ported", ".berimbau/agents/builder.md")
	wantExit(t, r, 0, "main", "HEAD")
}

func TestTemplateTrailerAcceptsNAWithReason(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("fix(board): a lesson\n\nTemplate: n/a only this repo runs make quick", ".berimbau/checks/tests")
	out := wantExit(t, r, 0, "main", "HEAD")
	if !strings.Contains(out, "1 commits touch the board") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerRejectsNAWithoutReason(t *testing.T) {
	for _, trailer := range []string{"Template: n/a", "Template: n/a  "} {
		r := newRepo(t)
		r.branch()
		r.commit("fix(board): a lesson\n\n"+trailer, ".berimbau/checks/tests")
		wantExit(t, r, 1, "main", "HEAD")
	}
}

func TestTemplateTrailerNamesCommitAndLine(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("chore(board): raise the weight", ".berimbau/board.toml")
	short := r.git("rev-parse", "--short", "HEAD")
	out := wantExit(t, r, 1, "main", "HEAD")
	for _, want := range []string{short, "chore(board): raise the weight", ".berimbau/board.toml",
		"Template: ported", "Template: n/a <reason>"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestTemplateTrailerIgnoresOtherPaths(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("feat: other files", "internal/cli/initfiles/x", "README.md", ".berimbau/auto-merge")
	wantExit(t, r, 0, "main", "HEAD")
}

func TestTemplateTrailerChecksEachCommit(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("fix(board): first\n\nTemplate: ported", ".berimbau/agents/builder.md")
	r.commit("fix(board): second", ".berimbau/agents/fixer.md")
	out := wantExit(t, r, 1, "main", "HEAD")
	if !strings.Contains(out, "fix(board): second") || strings.Contains(out, "fix(board): first") {
		t.Errorf("output names the wrong commits:\n%s", out)
	}
}

func TestTemplateTrailerTrailerMustBeInTrailerBlock(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("fix(board): a lesson\n\nTemplate: ported\n\nMore words after it.", ".berimbau/agents/builder.md")
	wantExit(t, r, 1, "main", "HEAD")
}

func TestTemplateTrailerExemptsCommitsOnMain(t *testing.T) {
	r := newRepo(t)
	r.commit("fix(board): old, on main", ".berimbau/checks/tests")
	r.branch()
	r.commit("docs: nothing of the board", "README.md")
	r.git("switch", "-q", "main")
	r.commit("fix(board): later, on main", ".berimbau/agents/builder.md")
	r.git("switch", "-q", "work")
	wantExit(t, r, 0, "main", "HEAD")
}

func TestTemplateTrailerEmptyRange(t *testing.T) {
	r := newRepo(t)
	out := wantExit(t, r, 0, "main", "main")
	if !strings.Contains(out, "0 commits") {
		t.Errorf("output %q", out)
	}
}

func TestTemplateTrailerMergeOfMainIsNotBlamed(t *testing.T) {
	r := newRepo(t)
	fork := r.git("rev-parse", "HEAD")
	r.branch()
	r.commit("docs: on the branch", "README.md")
	r.git("switch", "-q", "main")
	r.commit("fix(board): on main, no trailer", ".berimbau/checks/tests")
	r.git("switch", "-q", "work")
	r.git("merge", "-q", "--no-ff", "-m", "Merge main", "main")
	wantExit(t, r, 0, "main", "HEAD")
	// A base from before main's commit sees it through the merge: it is main's, not
	// the branch's, and the merge is not blamed for it.
	out := wantExit(t, r, 0, fork, "HEAD")
	if strings.Contains(out, "Merge main") || strings.Contains(out, "on main") {
		t.Errorf("main's change is blamed:\n%s", out)
	}
}

func TestTemplateTrailerUnknownRef(t *testing.T) {
	r := newRepo(t)
	wantExit(t, r, 2, "nope", "HEAD")
}

func TestTemplateTrailerKeepsOtherTrailers(t *testing.T) {
	r := newRepo(t)
	r.branch()
	r.commit("fix(board): a lesson\n\nBody.\n\nCo-Authored-By: Someone <a@example.com>\nTemplate: ported", ".berimbau/agents/shipper.md")
	wantExit(t, r, 0, "main", "HEAD")
}

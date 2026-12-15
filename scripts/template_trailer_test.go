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
	script, err := filepath.Abs("template-trailer")
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Dir = r.dir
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

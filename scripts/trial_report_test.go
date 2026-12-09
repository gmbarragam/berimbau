package scripts

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// go test -count=1 -v -run TestTrialReportOnThisRepository ./scripts -args -trial-report=origin/main
var trialRev = flag.String("trial-report", "", "run scripts/trial-report on this repository at this rev")

// trialDay is the committer date of every fixture commit: an order taken from dates
// would have nothing to go by.
const trialDay = "2026-12-09"

type trialRepo struct {
	t   *testing.T
	dir string
}

// newTrialRepo is a repository whose main has one plain commit.
func newTrialRepo(t *testing.T) trialRepo {
	t.Helper()
	r := trialRepo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.commit("base")
	return r
}

func (r trialRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_COMMITTER_DATE="+trialDay+"T12:00:00Z", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r trialRepo) head() string { return r.git("rev-parse", "HEAD") }

// commit adds a file of its own, so that no revert in a fixture conflicts.
func (r trialRepo) commit(name string) string {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(name+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.git("add", name)
	r.git("commit", "-q", "-m", name)
	return r.head()
}

// merge merges a new one-commit branch into main and returns both commits.
func (r trialRepo) merge(name, subject, body string) (merge, brought string) {
	r.t.Helper()
	r.git("checkout", "-q", "-b", name)
	brought = r.commit(name)
	r.git("checkout", "-q", "main")
	r.git("merge", "-q", "--no-ff", "-m", subject, "-m", body, name)
	return r.head(), brought
}

const autoBody = "auto-merged: two-way door (rung 6 trial)"

func (r trialRepo) autoMerge(n int) (merge, brought string) {
	r.t.Helper()
	return r.merge(fmt.Sprintf("card-%d", n), fmt.Sprintf("Merge pull request #%d from o/card/x", n), autoBody)
}

func (r trialRepo) revert(args ...string) string {
	r.t.Helper()
	r.git(append([]string{"revert", "--no-edit"}, args...)...)
	return r.head()
}

func autoLine(sha string, n int) string {
	return fmt.Sprintf("auto-merge %s #%d %s\n", sha, n, trialDay)
}

func revertLine(sha string, n int) string {
	return fmt.Sprintf("revert %s of #%d %s\n", sha, n, trialDay)
}

// trialReport runs the script in dir and returns its output and exit status.
func trialReport(t *testing.T, dir string, env []string, args ...string) (string, int) {
	t.Helper()
	script, err := filepath.Abs("trial-report")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("trial-report: %v", err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func wantReport(t *testing.T, r trialRepo, code int, want string, args ...string) {
	t.Helper()
	out, got := trialReport(t, r.dir, nil, args...)
	if got != code || out != want {
		t.Errorf("trial-report %q: exit %d, output:\n%swant exit %d, output:\n%s", args, got, out, code, want)
	}
}

func TestTrialReport(t *testing.T) {
	r := newTrialRepo(t)
	one, _ := r.autoMerge(1)
	two, _ := r.autoMerge(2)
	merged := autoLine(one, 1) + autoLine(two, 2)
	wantReport(t, r, 0, merged+"stop rule: holds\n")

	undo := r.revert("-m", "1", one)
	wantReport(t, r, 1, merged+revertLine(undo, 1)+"stop rule: broken by "+undo+"\n")
}

func TestTrialReportRevertOfABroughtCommit(t *testing.T) {
	r := newTrialRepo(t)
	one, _ := r.autoMerge(1)
	two, brought := r.autoMerge(2)
	undo := r.revert(brought)
	wantReport(t, r, 1, autoLine(one, 1)+autoLine(two, 2)+revertLine(undo, 2)+"stop rule: broken by "+undo+"\n")
}

func TestTrialReportNamesTheFirstRevert(t *testing.T) {
	r := newTrialRepo(t)
	one, _ := r.autoMerge(1)
	two, _ := r.autoMerge(2)
	first := r.revert("-m", "1", two)
	second := r.revert("-m", "1", one)
	wantReport(t, r, 1, autoLine(one, 1)+autoLine(two, 2)+
		revertLine(first, 2)+revertLine(second, 1)+"stop rule: broken by "+first+"\n")
}

func TestTrialReportWithoutAPRNumber(t *testing.T) {
	r := newTrialRepo(t)
	m, _ := r.merge("x", "Merge branch 'x'", autoBody)
	wantReport(t, r, 0, "auto-merge "+m+" #? "+trialDay+"\nstop rule: holds\n")
}

func TestTrialReportIgnoresWhatIsNotARevertOfAnAutoMerge(t *testing.T) {
	const holds = "stop rule: holds\n"
	t.Run("no merges", func(t *testing.T) {
		wantReport(t, newTrialRepo(t), 0, holds)
	})
	t.Run("revert of a commit on main", func(t *testing.T) {
		r := newTrialRepo(t)
		one, _ := r.autoMerge(1)
		r.revert(r.commit("direct"))
		wantReport(t, r, 0, autoLine(one, 1)+holds)
	})
	t.Run("revert of an owner's merge", func(t *testing.T) {
		r := newTrialRepo(t)
		m, _ := r.merge("owner", "Merge pull request #3 from o/card/y", "by hand")
		r.revert("-m", "1", m)
		wantReport(t, r, 0, holds)
	})
	t.Run("phrase quoted mid-line", func(t *testing.T) {
		r := newTrialRepo(t)
		m, _ := r.merge("quote", "Merge pull request #4 from o/card/y", "docs: what auto-merged: two-way door means")
		r.revert("-m", "1", m)
		wantReport(t, r, 0, holds)
	})
	t.Run("branch reverted itself before merging", func(t *testing.T) {
		r := newTrialRepo(t)
		r.git("checkout", "-q", "-b", "card")
		r.revert(r.commit("oops"))
		r.git("checkout", "-q", "main")
		r.git("merge", "-q", "--no-ff", "-m", "Merge pull request #5 from o/card/x", "-m", autoBody, "card")
		wantReport(t, r, 0, autoLine(r.head(), 5)+holds)
	})
	t.Run("revert on an unmerged branch", func(t *testing.T) {
		r := newTrialRepo(t)
		one, _ := r.autoMerge(1)
		r.git("checkout", "-q", "-b", "undo")
		undo := r.revert("-m", "1", one)
		r.git("checkout", "-q", "main")
		wantReport(t, r, 0, autoLine(one, 1)+holds, "main")
		wantReport(t, r, 1, autoLine(one, 1)+revertLine(undo, 1)+"stop rule: broken by "+undo+"\n", "undo")
	})
}

// git revert --reference writes a short sha.
func TestTrialReportShortRevertSha(t *testing.T) {
	r := newTrialRepo(t)
	one, brought := r.autoMerge(1)
	r.git("commit", "-q", "--allow-empty", "-m", "undo", "-m", "This reverts commit "+brought[:12]+" (card-1, "+trialDay+").")
	undo := r.head()
	wantReport(t, r, 1, autoLine(one, 1)+revertLine(undo, 1)+"stop rule: broken by "+undo+"\n")
}

func wantCannotTell(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	out, code := trialReport(t, dir, env, args...)
	if code != 2 || strings.Contains(out, "stop rule:") {
		t.Errorf("trial-report %q: exit %d, want 2 and no verdict:\n%s", args, code, out)
	}
}

func TestTrialReportCannotTell(t *testing.T) {
	r := newTrialRepo(t)
	one, _ := r.autoMerge(1)
	r.revert("-m", "1", one)
	t.Run("unknown rev", func(t *testing.T) {
		wantCannotTell(t, r.dir, nil, "no-such-rev")
		wantCannotTell(t, r.dir, nil, "")
	})
	t.Run("two arguments", func(t *testing.T) {
		wantCannotTell(t, r.dir, nil, "main", "main")
	})
	t.Run("not a repository", func(t *testing.T) {
		dir := t.TempDir()
		wantCannotTell(t, dir, []string{"GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir)})
	})
	t.Run("shallow clone", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "shallow")
		r.git("clone", "-q", "--depth", "1", "file://"+r.dir, dir)
		wantCannotTell(t, dir, nil)
	})
	// A git that fails half way must not leave a verdict behind.
	for _, sub := range []string{"rev-parse", "rev-list", "log"} {
		t.Run("git "+sub+" fails", func(t *testing.T) {
			real, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			fake := "#!/bin/sh\n[ \"$1\" = " + sub + " ] && exit 1\nexec '" + real + "' \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(fake), 0o755); err != nil {
				t.Fatal(err)
			}
			wantCannotTell(t, r.dir, []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")})
		})
	}
}

func TestTrialReportIsExecutable(t *testing.T) {
	info, err := os.Stat("trial-report")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("mode %v, want executable", info.Mode())
	}
}

func TestTrialReportOnThisRepository(t *testing.T) {
	if *trialRev == "" {
		t.Skip("reads this repository's history: run with -args -trial-report=origin/main")
	}
	out, code := trialReport(t, ".", nil, *trialRev)
	t.Logf("scripts/trial-report %s: exit %d\n%s", *trialRev, code, out)
	if code != 0 && code != 1 {
		t.Errorf("exit %d: cannot tell", code)
	}
}

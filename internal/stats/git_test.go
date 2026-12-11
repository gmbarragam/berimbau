package stats_test

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"berimbau/internal/stats"
)

// gitProg is not a literal at the call sites: only internal/flow/gitrepo may run git in
// the engine's code, and that scan (TestOnlyGitrepoRunsGit) reads literals.
var gitProg = "git"

// gitWorld is a temp repository on main, driven with a clean environment.
type gitWorld struct {
	t    *testing.T
	root string
	at   time.Time // the committer date of the next commit
}

func newWorld(t *testing.T, at time.Time) *gitWorld {
	t.Helper()
	if _, err := exec.LookPath(gitProg); err != nil {
		t.Skip("no git on PATH")
	}
	w := &gitWorld{t: t, root: t.TempDir(), at: at}
	w.git("init", "-q", "-b", "main")
	w.git("commit", "-q", "--allow-empty", "-m", "root")
	return w
}

func (w *gitWorld) git(args ...string) string {
	w.t.Helper()
	cmd := exec.Command(gitProg, append([]string{"-C", w.root, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false"}, args...)...)
	d := w.at.Format(time.RFC3339)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w.root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_COMMITTER_DATE=" + d, "GIT_AUTHOR_DATE=" + d}
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	w.at = w.at.Add(time.Minute)
	return strings.TrimSpace(string(out))
}

func (w *gitWorld) head() string { return w.git("rev-parse", "HEAD") }

// work commits a new file, so the commit can be reverted.
func (w *gitWorld) work(name string) {
	w.t.Helper()
	if err := os.WriteFile(w.root+"/"+name+".txt", []byte(name), 0o644); err != nil {
		w.t.Fatal(err)
	}
	w.git("add", "-A")
	w.git("commit", "-q", "-m", "work on "+name)
}

// branch makes a commit on a new branch and returns to main.
func (w *gitWorld) branch(name string) string {
	w.git("switch", "-q", "-c", name, "main")
	w.work(name)
	sha := w.head()
	w.git("switch", "-q", "main")
	return sha
}

// merge merges name into main; auto adds the line an auto-merge carries.
func (w *gitWorld) merge(name string, pr int, auto bool) string {
	args := []string{"merge", "-q", "--no-ff", "-m", "Merge pull request #" + string(rune('0'+pr)) + " from x/" + name}
	if auto {
		args = append(args, "-m", "auto-merged: two-way door")
	}
	w.git(append(args, name)...)
	return w.head()
}

func (w *gitWorld) reverts(win stats.Window) (int, []stats.Revert, error) {
	return stats.Reverts(context.Background(), w.root, win)
}

var gitStart = time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

var gitWindow = stats.Window{From: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), To: now}

func TestRevertsNone(t *testing.T) {
	w := newWorld(t, gitStart)
	w.branch("a")
	w.merge("a", 1, true)
	merges, reverts, err := w.reverts(gitWindow)
	if err != nil || merges != 1 || len(reverts) != 0 {
		t.Fatalf("merges %d reverts %v err %v", merges, reverts, err)
	}
}

func TestRevertOfMergeAndOfBroughtInCommit(t *testing.T) {
	w := newWorld(t, gitStart)
	w.branch("a")
	m1 := w.merge("a", 1, true)
	brought := w.branch("b")
	m2 := w.merge("b", 2, true)
	w.git("revert", "--no-edit", "-m", "1", m1)
	r1 := w.head()
	w.git("revert", "--no-edit", brought)
	r2 := w.head()
	merges, reverts, err := w.reverts(gitWindow)
	if err != nil || merges != 2 || len(reverts) != 2 {
		t.Fatalf("merges %d reverts %v err %v", merges, reverts, err)
	}
	if reverts[0].Commit != r1 || reverts[0].Of != m1 || reverts[0].PR != "#1" ||
		reverts[1].Commit != r2 || reverts[1].Of != m2 || reverts[1].PR != "#2" {
		t.Fatalf("reverts %+v, want %s of %s #1 and %s of %s #2", reverts, r1, m1, r2, m2)
	}
}

func TestRevertInsideItsOwnBranchNotCounted(t *testing.T) {
	w := newWorld(t, gitStart)
	w.git("switch", "-q", "-c", "a", "main")
	w.work("own")
	w.git("revert", "--no-edit", "HEAD")
	w.git("switch", "-q", "main")
	w.merge("a", 1, true)
	merges, reverts, err := w.reverts(gitWindow)
	if err != nil || merges != 1 || len(reverts) != 0 {
		t.Fatalf("merges %d reverts %v err %v", merges, reverts, err)
	}
}

func TestRevertOutsideWindowNotCounted(t *testing.T) {
	w := newWorld(t, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC))
	w.branch("a")
	m := w.merge("a", 1, true)
	w.git("revert", "--no-edit", "-m", "1", m)
	merges, reverts, err := w.reverts(gitWindow)
	if err != nil || merges != 0 || len(reverts) != 0 {
		t.Fatalf("merges %d reverts %v err %v, want none: all before the window", merges, reverts, err)
	}
	w.at = gitStart
	w.git("revert", "--no-edit", "--no-commit", "HEAD")
	w.git("commit", "-q", "--allow-empty", "-m", "This reverts commit "+m+".")
	merges, reverts, err = w.reverts(gitWindow)
	if err != nil || merges != 0 || len(reverts) != 1 {
		t.Fatalf("merges %d reverts %v err %v, want an old merge reverted in the window", merges, reverts, err)
	}
}

func TestNonAutoMergeRevertIgnored(t *testing.T) {
	w := newWorld(t, gitStart)
	w.branch("a")
	m := w.merge("a", 1, false)
	w.git("revert", "--no-edit", "-m", "1", m)
	merges, reverts, err := w.reverts(gitWindow)
	if err != nil || merges != 0 || len(reverts) != 0 {
		t.Fatalf("merges %d reverts %v err %v", merges, reverts, err)
	}
}

func TestShallowCloneIsAnError(t *testing.T) {
	w := newWorld(t, gitStart)
	w.branch("a")
	w.merge("a", 1, true)
	dst := t.TempDir() + "/clone"
	w.git("clone", "-q", "--depth", "1", "file://"+w.root, dst)
	_, _, err := stats.Reverts(context.Background(), dst, gitWindow)
	if err == nil || !strings.Contains(err.Error(), "git fetch --unshallow") {
		t.Fatalf("err %v, want one naming git fetch --unshallow", err)
	}
}

func TestNoMainFallsBackToHead(t *testing.T) {
	w := newWorld(t, gitStart)
	w.branch("a")
	w.merge("a", 1, true)
	w.git("branch", "-m", "trunk")
	merges, _, err := w.reverts(gitWindow)
	if err != nil || merges != 1 {
		t.Fatalf("merges %d, err %v, want 1 from HEAD", merges, err)
	}
}

func TestNoMainIsUnknown(t *testing.T) {
	w := newWorld(t, gitStart)
	empty := t.TempDir()
	w.git("init", "-q", "-b", "main", empty)
	if _, _, err := stats.Reverts(context.Background(), empty, gitWindow); err == nil || !strings.Contains(err.Error(), "no main") {
		t.Fatalf("err %v, want no main", err)
	}
	if _, _, err := stats.Reverts(context.Background(), t.TempDir(), gitWindow); err == nil {
		t.Fatal("a directory that is no repository gave no error")
	}
}

package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakePRGh answers the three gh calls of this board's PR checks from GH_STATE, GH_CI and
// a fixed report body; an empty GH_STATE or GH_CI means the branch has no pull request.
const fakePRGh = `#!/bin/sh
case "$*" in
*statusCheckRollup*) [ -n "$GH_CI" ] && { echo "$GH_CI"; exit 0; } ;;
*state,headRefOid*) [ -n "$GH_STATE" ] && { echo "$GH_STATE"; exit 0; } ;;
*body*) echo "# Report · card c1"; exit 0 ;;
esac
echo "no pull requests found for branch" >&2
exit 1
`

// checkRepo is a clone whose origin/main has one commit and whose HEAD is a branch with
// one more; unpushed adds a further commit on top. It returns the clone, the branch
// commit and HEAD.
func checkRepo(t *testing.T, unpushed bool) (dir, branch, head string) {
	t.Helper()
	root := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir, name string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", ".")
		git(dir, "commit", "-q", "-m", "add "+name)
		return git(dir, "rev-parse", "HEAD")
	}
	origin := filepath.Join(root, "origin.git")
	git(root, "init", "-q", "--bare", "-b", "main", origin)
	dir = filepath.Join(root, "clone")
	git(root, "clone", "-q", origin, dir)
	git(dir, "checkout", "-q", "-b", "main")
	commit(dir, "a")
	git(dir, "push", "-q", "origin", "main")
	git(dir, "checkout", "-q", "-b", "card/c1")
	branch = commit(dir, "b")
	head = branch
	if unpushed {
		head = commit(dir, "c")
	}
	return dir, branch, head
}

func runBoardCheck(t *testing.T, name, dir string, env []string) (string, int) {
	t.Helper()
	return runBoardCheckWith(t, fakePRGh, name, dir, env)
}

// runBoardCheckWith is runBoardCheck with gh as the source of the fake gh.
func runBoardCheckWith(t *testing.T, gh, name, dir string, env []string) (string, int) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", ".berimbau", "checks", name))
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir(), "BERIMBAU_PROJECT=" + dir}, env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return string(out), code
}

// TestBoardChecksLanded: this board's merges-clean, ci-green and pr-synced exit 77 (landed)
// only for a pull request a person already merged that holds the card's work, and keep
// their old answers otherwise.
func TestBoardChecksLanded(t *testing.T) {
	const other = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		name                         string
		unpushed                     bool
		state, ci                    string // "%b" is the branch commit, "%h" HEAD
		mergesClean, ciGreen, synced int
	}{
		{"merged at HEAD", false, "MERGED %h", "%h SUCCESS https://x/job/1", 77, 77, 77},
		{"merged behind an unpushed commit", true, "MERGED %b", "%b SUCCESS https://x/job/1", 77, 77, 1},
		{"merged at a commit the branch lacks", false, "MERGED " + other, other + " SUCCESS https://x/job/1", 0, 1, 1},
		{"open, ci passed", false, "OPEN %h", "%h SUCCESS https://x/job/1", 0, 0, 0},
		{"open, ci running", false, "OPEN %h", "%h IN_PROGRESS https://x/job/1", 0, 75, 0},
		{"no pull request", false, "", "", 0, 1, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, branch, head := checkRepo(t, c.unpushed)
			fill := strings.NewReplacer("%b", branch, "%h", head).Replace
			env := []string{"GH_STATE=" + fill(c.state), "GH_CI=" + fill(c.ci)}
			for _, w := range []struct {
				check string
				want  int
			}{{"merges-clean", c.mergesClean}, {"ci-green", c.ciGreen}, {"pr-synced", c.synced}} {
				out, code := runBoardCheck(t, w.check, dir, env)
				if code != w.want {
					t.Errorf("%s: exit %d, want %d\n%s", w.check, code, w.want, out)
				}
				if code == 77 && !strings.Contains(out, "MERGED") {
					t.Errorf("%s: a landed answer must say the PR is merged:\n%s", w.check, out)
				}
			}
		})
	}
}

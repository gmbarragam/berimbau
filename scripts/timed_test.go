package scripts

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var (
	timedBuild sync.Once
	timedBin   string
	timedErr   error
)

// timedBinary builds ./timed once per test run and returns its absolute path.
func timedBinary(t *testing.T) string {
	t.Helper()
	timedBuild.Do(func() {
		dir, err := os.MkdirTemp("", "timed-bin-")
		if err != nil {
			timedErr = err
			return
		}
		sharedDirs = append(sharedDirs, dir)
		timedBin = filepath.Join(dir, "timed")
		if out, err := exec.Command("go", "build", "-o", timedBin, "./timed").CombinedOutput(); err != nil {
			timedErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if timedErr != nil {
		t.Fatal(timedErr)
	}
	return timedBin
}

// timed runs the timed program with args in dir ("" is the scripts directory) and returns
// stdout, stderr and the exit code.
func timed(t *testing.T, dir, tmp string, args ...string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(timedBinary(t), args...)
	cmd.Dir = dir
	if tmp != "" {
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

func outLines(s string) []string { return strings.Split(strings.TrimSpace(s), "\n") }

func timedLines(s string) []string {
	var out []string
	for _, l := range outLines(s) {
		if strings.HasPrefix(l, "timed: exit ") {
			out = append(out, l)
		}
	}
	return out
}

// lastTimed returns the wall and CPU seconds of the last line, which must report code.
func lastTimed(t *testing.T, out string, code int) (wall, cpu float64) {
	t.Helper()
	ls := outLines(out)
	last := ls[len(ls)-1]
	m := regexp.MustCompile(`^timed: exit (\d+), (\d+\.\d) s, (\d+\.\d) s cpu$`).FindStringSubmatch(last)
	if m == nil || m[1] != strconv.Itoa(code) {
		t.Fatalf("last line %q, want the timed line of exit %d", last, code)
	}
	wall, _ = strconv.ParseFloat(m[2], 64)
	cpu, _ = strconv.ParseFloat(m[3], 64)
	return wall, cpu
}

func TestTimedReportsTimeAndExitCode(t *testing.T) {
	out, _, code := timed(t, "", "", "--", "sleep", "0.3")
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	wall, cpu := lastTimed(t, out, 0)
	if wall < 0.3 || wall > 2 {
		t.Errorf("wall %v s, want between 0.3 and 2", wall)
	}
	if wall <= cpu {
		t.Errorf("a sleeping command: wall %v s, want above cpu %v s", wall, cpu)
	}
}

// The CPU is burnt by a child of the command, which the command waits for.
func TestTimedReportsCPUOfChildren(t *testing.T) {
	out, _, code := timed(t, "", "", "--", "sh", "-c",
		`sh -c 'i=0; while [ $i -lt 400000 ]; do i=$((i+1)); done'; true`)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if _, cpu := lastTimed(t, out, 0); cpu <= 0 {
		t.Errorf("cpu %v s, want above 0:\n%s", cpu, out)
	}
}

func TestTimedKeepsFailingExitCode(t *testing.T) {
	out, _, code := timed(t, "", "", "--", "sh", "-c", "exit 7")
	if code != 7 {
		t.Errorf("exit %d, want 7", code)
	}
	lastTimed(t, out, 7)
}

func TestTimedCommandNotFound(t *testing.T) {
	out, _, code := timed(t, "", "", "--", "berimbau-no-such-command")
	if code != 127 {
		t.Errorf("exit %d, want 127", code)
	}
	if _, cpu := lastTimed(t, out, 127); cpu != 0 {
		t.Errorf("cpu %v s, want 0", cpu)
	}
}

func TestTimedPassesCommandOutput(t *testing.T) {
	out, _, _ := timed(t, "", "", "--", "echo", "hi")
	hi, stamp := strings.Index(out, "hi"), strings.Index(out, "timed:")
	if hi < 0 || stamp < 0 || hi > stamp {
		t.Errorf("want hi before the timed line:\n%s", out)
	}
}

func TestTimedNice(t *testing.T) {
	if _, err := exec.LookPath("nice"); err != nil {
		t.Skip("no nice")
	}
	out, _, code := timed(t, "", "", "--nice", "--", "sh", "-c", "nice")
	if code != 0 || !strings.Contains(out, "19") {
		t.Errorf("exit %d, want niceness 19:\n%s", code, out)
	}
}

func TestTimedRejectsBadUsage(t *testing.T) {
	for _, args := range [][]string{{"true"}, {"--"}, {"--nice"}, {"--bogus", "--", "true"}, {"--ref"}} {
		out, errOut, code := timed(t, "", "", args...)
		if code != 2 || !strings.Contains(errOut, "usage:") || strings.Contains(out, "timed:") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

// timedRepo makes a repository whose file is "old" in HEAD~1 and "new" in HEAD.
func timedRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.name", "t")
	git("config", "user.email", "t@example.com")
	git("config", "commit.gpgsign", "false")
	for _, v := range []string{"old", "new"} {
		if err := os.WriteFile(filepath.Join(dir, "file"), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "file")
		git("commit", "-q", "-m", v)
	}
	return dir
}

func worktrees(t *testing.T, repo string) int {
	t.Helper()
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(out), "worktree ")
}

func TestTimedRefRunsInWorktreeOfTheRef(t *testing.T) {
	repo := timedRepo(t)
	out, _, code := timed(t, repo, "", "--ref", "HEAD~1", "--", "cat", "file")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	old, nu := strings.Index(out, "old"), strings.LastIndex(out, "new")
	if old < 0 || nu < old {
		t.Errorf("want old then new:\n%s", out)
	}
	if n := strings.Count(out, "timed: exit 0, "); n != 2 {
		t.Errorf("%d timed lines, want 2:\n%s", n, out)
	}
}

func TestTimedRefLeavesNoWorktree(t *testing.T) {
	repo := timedRepo(t)
	for _, c := range []struct {
		cmd  []string
		code int
	}{{[]string{"cat", "file"}, 0}, {[]string{"sh", "-c", "exit 3"}, 3}} {
		tmp := t.TempDir()
		_, _, code := timed(t, repo, tmp, append([]string{"--ref", "HEAD~1", "--"}, c.cmd...)...)
		if code != c.code {
			t.Errorf("%v: exit %d, want %d", c.cmd, code, c.code)
		}
		if n := worktrees(t, repo); n != 1 {
			t.Errorf("%v: %d worktrees, want 1", c.cmd, n)
		}
		if left, _ := os.ReadDir(tmp); len(left) != 0 {
			t.Errorf("%v: temp dir not empty: %v", c.cmd, left)
		}
	}
}

func TestTimedRefUnknownRef(t *testing.T) {
	repo := timedRepo(t)
	tmp := t.TempDir()
	out, _, code := timed(t, repo, tmp, "--ref", "nosuchref", "--", "true")
	if code != 2 || strings.Contains(out, "timed:") {
		t.Errorf("exit %d, output %q", code, out)
	}
	if n := worktrees(t, repo); n != 1 {
		t.Errorf("%d worktrees, want 1", n)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp dir not empty: %v", left)
	}
}

func TestTimedRefFailureOfRefRunStillRunsTree(t *testing.T) {
	repo := timedRepo(t)
	out, _, code := timed(t, repo, "", "--ref", "HEAD~1", "--", "sh", "-c", `test "$(cat file)" = new`)
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	ls := timedLines(out)
	if len(ls) != 2 || !strings.HasPrefix(ls[0], "timed: exit 1, ") || !strings.HasPrefix(ls[1], "timed: exit 0, ") {
		t.Errorf("timed lines %v", ls)
	}
}

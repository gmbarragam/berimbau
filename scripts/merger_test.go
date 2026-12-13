package scripts

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// mergerRepo is a clone whose origin/main has scripts/two-way-door and whose HEAD adds
// path, with text, on a branch, with a fake gh on PATH that logs its arguments.
func mergerRepo(t *testing.T, path, text string) (dir, ghLog string, env []string) {
	t.Helper()
	root := t.TempDir()
	origin, dir, bin := filepath.Join(root, "origin.git"), filepath.Join(root, "work"), filepath.Join(root, "bin")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", origin).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	git("remote", "add", "origin", origin)
	door, err := os.ReadFile("two-way-door")
	if err != nil {
		t.Fatal(err)
	}
	write("scripts/two-way-door", string(door))
	git("add", ".")
	git("commit", "-q", "-m", "base")
	git("push", "-q", "origin", "main")
	git("checkout", "-q", "-b", "card/x")
	write(path, text)
	git("add", ".")
	git("commit", "-q", "-m", "change")

	ghLog = filepath.Join(root, "gh.log")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$*\" >> " + ghLog + "\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	runDir := filepath.Join(root, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + root,
		"BERIMBAU_WORKSPACE=" + dir, "BERIMBAU_CARD_ID=01card", "BERIMBAU_RUN_DIR=" + runDir}
	return dir, ghLog, env
}

func runMerger(t *testing.T, env []string) (string, int) {
	t.Helper()
	merger, err := filepath.Abs("../.berimbau/agents/merger")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", merger)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	}
	t.Fatalf("merger: %v\n%s", err, out)
	return "", 0
}

// fakeGh replaces the gh of mergerRepo: it logs its arguments, then runs the shell
// text merge for `pr merge` and view for `pr view`.
func fakeGh(t *testing.T, ghLog, merge, view string) {
	t.Helper()
	fake := "#!/bin/sh\necho \"$*\" >> " + ghLog + "\ncase \"$1 $2\" in\n\"pr merge\")\n" + merge +
		"\n;;\n\"pr view\")\n" + view + "\n;;\nesac\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(ghLog), "bin", "gh"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
}

// metaPath is the meta.json of the run that mergerRepo's env names.
func metaPath(env []string) string {
	return filepath.Join(strings.TrimPrefix(env[len(env)-1], "BERIMBAU_RUN_DIR="), "meta.json")
}

func metaSummary(t *testing.T, env []string) string {
	t.Helper()
	data, err := os.ReadFile(metaPath(env))
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Text struct{ Summary string } `json:"text"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	return meta.Text.Summary
}

func wantNoMeta(t *testing.T, env []string) {
	t.Helper()
	if data, err := os.ReadFile(metaPath(env)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("meta.json %q (%v), want none", data, err)
	}
}

func TestMergerMergesATwoWayDoor(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	out, code := runMerger(t, env)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	calls, _ := os.ReadFile(ghLog)
	if !strings.HasPrefix(string(calls), "pr merge --merge") {
		t.Errorf("gh calls %q, want a pr merge", calls)
	}
	wantNoMeta(t, env)
}

func TestMergerParksARefusedMerge(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	const first = "X Pull request #1 is not mergeable: the base branch policy prohibits the merge."
	const second = "To have the pull request merged after all the requirements have been met, add the --auto flag."
	const third = "To use administrator privileges to immediately merge the pull request, add the --admin flag."
	fakeGh(t, ghLog, "printf '%s\\n' '"+first+"' '"+second+"' '"+third+"' >&2\nexit 1", "echo OPEN")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	summary := metaSummary(t, env)
	question, detail, _ := strings.Cut(summary, "\n")
	if want := "GitHub did not merge the PR: " + first + "; merge it yourself, then berimbau ok 01card"; question != want {
		t.Errorf("first summary line %q, want %q", question, want)
	}
	if want := first + "\n" + second + "\n" + third; detail != want {
		t.Errorf("detail %q, want every gh line %q", detail, want)
	}
	calls, _ := os.ReadFile(ghLog)
	if n := strings.Count(string(calls), "pr merge"); n != 1 {
		t.Errorf("%d pr merge calls, want 1: %q", n, calls)
	}
}

func TestMergerParksARefusedMergeWithoutOutput(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
	fakeGh(t, ghLog, "exit 1", "exit 1")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	question, _, _ := strings.Cut(metaSummary(t, env), "\n")
	if !strings.Contains(question, "gh printed nothing") {
		t.Errorf("first summary line %q, want gh printed nothing", question)
	}
}

func TestMergerAcceptsAnAlreadyMergedPR(t *testing.T) {
	for _, c := range []struct{ name, merge, view string }{
		{"gh says so", "echo '! Pull request #1 was already merged' >&2\nexit 1", "echo OPEN"},
		{"pr view says so", "echo 'something else went wrong' >&2\nexit 1", "echo MERGED"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
			fakeGh(t, ghLog, c.merge, c.view)
			out, code := runMerger(t, env)
			if code != 0 {
				t.Fatalf("exit %d, want 0:\n%s", code, out)
			}
			wantNoMeta(t, env)
		})
	}
}

func TestMergerFailsBeforeTheMerge(t *testing.T) {
	// pushMain puts the change made by the git commands on origin's main.
	pushMain := func(t *testing.T, dir string, commands ...[]string) {
		t.Helper()
		commands = append(commands, []string{"commit", "-q", "-m", "change main"}, []string{"push", "-q", "origin", "HEAD:main"})
		for _, args := range commands {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	for _, c := range []struct {
		name    string
		breakIt func(t *testing.T, dir string)
	}{
		{"the fetch fails", func(t *testing.T, dir string) {
			cmd := exec.Command("git", "remote", "set-url", "origin", filepath.Join(dir, "nowhere"))
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}},
		{"main has no two-way-door", func(t *testing.T, dir string) {
			pushMain(t, dir, []string{"rm", "-q", "scripts/two-way-door"})
		}},
		{"two-way-door exits 2", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "scripts", "two-way-door"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			pushMain(t, dir, []string{"add", "scripts/two-way-door"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, ghLog, env := mergerRepo(t, "internal/engine/tick.go", "change\n")
			c.breakIt(t, dir)
			out, code := runMerger(t, env)
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, out)
			}
			if calls, err := os.ReadFile(ghLog); err == nil {
				t.Errorf("gh was called: %q", calls)
			}
			wantNoMeta(t, env)
		})
	}
}

func TestMergerParksAOneWayDoorForTheOwner(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "internal/event/event.go", "change\n")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	if calls, err := os.ReadFile(ghLog); err == nil {
		t.Errorf("a one-way door called gh: %q", calls)
	}
	var meta struct {
		Text struct{ Summary string } `json:"text"`
	}
	runDir := strings.TrimPrefix(env[len(env)-1], "BERIMBAU_RUN_DIR=")
	data, err := os.ReadFile(filepath.Join(runDir, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	first := strings.SplitN(meta.Text.Summary, "\n", 2)[0]
	if !strings.Contains(first, "berimbau approve 01card") || !strings.Contains(meta.Text.Summary, "internal/event/event.go") {
		t.Errorf("summary %q: want the approve command first and the one-way path", meta.Text.Summary)
	}
}

// A PR that rewrites the gate to call everything a two-way door is still judged by
// main's copy, which says the gate is one-way.
func TestMergerJudgesWithMainsCopyOfTheGate(t *testing.T) {
	_, ghLog, env := mergerRepo(t, "scripts/two-way-door", "#!/bin/sh\necho two-way door\nexit 0\n")
	out, code := runMerger(t, env)
	if code != 76 {
		t.Fatalf("exit %d, want 76 (needs a human):\n%s", code, out)
	}
	if calls, err := os.ReadFile(ghLog); err == nil {
		t.Errorf("a PR that loosens the gate called gh: %q", calls)
	}
}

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

// Package scripts holds the tests of the scripts in this directory.
package scripts

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The scenarios build berimbau and drive it, so go test ./... leaves them out:
// go test -count=1 -v ./scripts -args -verify
var scenarios = flag.Bool("verify", false, "run the tests that build berimbau and drive it with scripts/verify")

func needScenarios(t *testing.T) {
	t.Helper()
	if !*scenarios {
		t.Skip("builds and drives the binary: run with -args -verify")
	}
}

// verify runs scripts/verify with env added to this process's environment, and returns
// its output and exit status.
func verify(t *testing.T, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("python3", append([]string{"verify"}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("python3 verify: %v", err)
	}
	t.Logf("scripts/verify %q: exit %d\n%s", args, cmd.ProcessState.ExitCode(), out)
	return string(out), cmd.ProcessState.ExitCode()
}

// fakeGo is a PATH entry whose go fails, after leaving a mark that it ran.
func fakeGo(t *testing.T) (path, mark string) {
	t.Helper()
	dir := t.TempDir()
	mark = filepath.Join(dir, "ran")
	script := "#!/bin/sh\n: > '" + mark + "'\necho 'fake go: no build today' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), mark
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Errorf("%s is not empty: %v", dir, left)
	}
}

func TestVerifyHelp(t *testing.T) {
	out, code := verify(t, nil, "--help")
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	for _, want := range []string{"local", "github", "store-switch", "--keep", "#34", "serve", "capacity", "neighbour"} {
		if !strings.Contains(out, want) {
			t.Errorf("--help does not name %q", want)
		}
	}
	for _, bad := range []string{"runs only when named", "Runs by default"} {
		if strings.Contains(out, bad) {
			t.Errorf("--help still says %q", bad)
		}
	}
}

// With no --scenario every scenario runs, in the order of SCENARIOS; --scenario picks fewer.
func TestVerifyDefaultIsEveryScenario(t *testing.T) {
	const code = `
import runpy
v = runpy.run_path("verify")
print(",".join(v["chosen"](v["arguments"]([]))))
print(",".join(v["chosen"](v["arguments"](["--scenario", "serve"]))))
print(",".join(v["SCENARIOS"]))
`
	out, err := exec.Command("python3", "-c", code).CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	const all = "agent-setup,local,short-names,github,store-switch,serve,capacity,neighbour,boards-symlink,watch-wakes,lock-during-check,workspace-moved,install,stats,back,lessons,board-config,harness-chain,agy-harness"
	want := all + "\nserve\n" + all + "\n"
	if string(out) != want {
		t.Errorf("chosen names:\n%s\nwant:\n%s", out, want)
	}
}

func TestVerifyBadArguments(t *testing.T) {
	for _, c := range []struct {
		args []string
		bad  string
	}{
		{[]string{"--scenario", "nope"}, "'nope'"},
		{[]string{"--scenario", ""}, "''"},
		{[]string{"--bogus"}, "--bogus"},
		{[]string{"--harness", "pi"}, "'pi'"},
		{[]string{"--harness", "claude", "--scenario", "local"}, "--harness runs alone"},
	} {
		path, built := fakeGo(t)
		tmp := t.TempDir()
		out, code := verify(t, []string{path, "TMPDIR=" + tmp}, c.args...)
		if code != 2 || !strings.Contains(out, c.bad) {
			t.Errorf("%q: exit %d, want 2 and a message naming %s", c.args, code, c.bad)
		}
		if _, err := os.Stat(built); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q: go ran (%v), want nothing built", c.args, err)
		}
		wantEmpty(t, tmp)
	}
}

// The harness mode keeps the caller's HOME, so it guards the installed berimbau by hashing
// what that would read or run: a changed, created or removed file fails the run.
func TestVerifyHarnessFingerprintsTheInstall(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	const code = `
import os, runpy, sys
v = runpy.run_path("verify")
home, other = sys.argv[1], sys.argv[2]
cfg = os.path.join(home, ".config", "berimbau")
os.makedirs(cfg)
open(os.path.join(cfg, "config.toml"), "w").write("a")
paths = v["installed_paths"]({"HOME": home, "BERIMBAU_CONFIG": os.path.join(other, "config.toml")})
for want in (os.path.join(cfg, "config.toml"), os.path.join(cfg, "boards.toml"),
             os.path.join(other, "config.toml"), os.path.join(other, "boards.toml"),
             os.path.join(home, ".local", "bin", "berimbau"),
             os.path.join(home, ".config", "systemd", "user", "berimbau.service")):
    assert os.path.realpath(want) in paths, (want, paths)
before = v["fingerprint"](paths)
assert before[os.path.realpath(os.path.join(cfg, "boards.toml"))] == "absent"
open(os.path.join(cfg, "config.toml"), "w").write("b")
open(os.path.join(cfg, "boards.toml"), "w").write("")
after = v["fingerprint"](paths)
changed = sorted(os.path.basename(p) for p in paths if before[p] != after[p])
print(",".join(changed))
`
	out, err := exec.Command("python3", "-c", code, home, other).CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "boards.toml,config.toml" {
		t.Errorf("changed files %q, want boards.toml,config.toml", got)
	}
}

func TestVerifyIsExecutable(t *testing.T) {
	info, err := os.Stat("verify")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("scripts/verify has mode %v, want an executable bit", info.Mode())
	}
}

// A card held here keeps the reason in hold, not in its own reason and detail.
func TestVerifyDeadlineNamesTheHold(t *testing.T) {
	const code = `
import runpy
v = runpy.run_path("verify")
walk = v["card_to_done"]
walk.__globals__["DONE_TIMEOUT"] = -1
class Held:
    def berimbau(self, *args): pass
    def json(self, *args): return {"id": "c1"}
    def cards(self):
        return [{"id": "c1", "status": "ready", "hold": {"reason": "held-here", "detail": "why it waits"}}]
try:
    walk(Held(), "title", "review")
except v["Failure"] as e:
    print(e)
`
	out, err := exec.Command("python3", "-c", code).CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	for _, want := range []string{"held-here", "why it waits"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the deadline message has no %q: %s", want, out)
		}
	}
}

func TestVerifyIgnoresContractEnv(t *testing.T) {
	needScenarios(t)
	sentinel := filepath.Join(t.TempDir(), "config.toml")
	const content = "# the person's config: scripts/verify must not read or write it\nnot toml\n"
	if err := os.WriteFile(sentinel, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"BERIMBAU_CONTRACT=1", "BERIMBAU_CARD_ID=bogus", "BERIMBAU_CONFIG=" + sentinel}
	var bogus []string
	for _, name := range []string{"BERIMBAU_PROJECT", "BERIMBAU_WORKSPACE", "BERIMBAU_TREES"} {
		dir := t.TempDir()
		bogus = append(bogus, dir)
		env = append(env, name+"="+dir)
	}

	out, code := verify(t, env)
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	for _, want := range []string{
		"[local] $ berimbau init --runner none\nplatform local:", "[local] passed",
		"[github] $ berimbau init --runner none\nplatform github:", "[github] passed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the transcript has no %q", want)
		}
	}
	for _, name := range []string{"short-names", "store-switch", "serve", "capacity", "neighbour"} {
		if !strings.Contains(out, "["+name+"] passed") {
			t.Errorf("the bare run has no [%s] passed", name)
		}
	}
	const final = "verify: passed: agent-setup, local, short-names, github, store-switch, serve, capacity, neighbour"
	if !strings.Contains(out, final) {
		t.Errorf("the transcript has no %q", final)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != content {
		t.Errorf("the sentinel config changed: %q, %v", got, err)
	}
	for _, dir := range bogus {
		wantEmpty(t, dir)
	}
}

func TestVerifyAgentSetup(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "agent-setup")
	if code != 0 || !strings.Contains(out, "[agent-setup] passed") {
		t.Errorf("exit %d, want 0 and [agent-setup] passed", code)
	}
}

func TestVerifyStoreSwitch(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "store-switch")
	if code != 0 || !strings.Contains(out, "[store-switch] passed") {
		t.Errorf("exit %d, want 0 and [store-switch] passed", code)
	}
}

func TestVerifyShortNames(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "short-names")
	if code != 0 || !strings.Contains(out, "[short-names] passed") {
		t.Errorf("exit %d, want 0 and [short-names] passed\n%s", code, out)
	}
}

func TestVerifyServe(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "serve")
	if code != 0 || !strings.Contains(out, "[serve] passed") {
		t.Errorf("exit %d, want 0 and [serve] passed", code)
	}
}

func TestVerifyCapacity(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "capacity")
	if code != 0 || !strings.Contains(out, "[capacity] passed") {
		t.Errorf("exit %d, want 0 and [capacity] passed", code)
	}
}

func TestVerifyNeighbour(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "neighbour")
	if code != 0 || !strings.Contains(out, "[neighbour] passed") {
		t.Errorf("exit %d, want 0 and [neighbour] passed:\n%s", code, out)
	}
}

func TestVerifyWatchWakes(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "watch-wakes")
	if code != 0 || !strings.Contains(out, "[watch-wakes] passed") {
		t.Errorf("exit %d, want 0 and [watch-wakes] passed:\n%s", code, out)
	}
}

func TestVerifyLockDuringCheck(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "lock-during-check")
	if code != 0 || !strings.Contains(out, "[lock-during-check] passed") {
		t.Errorf("exit %d, want 0 and [lock-during-check] passed:\n%s", code, out)
	}
}

func TestVerifyWorkspaceMoved(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "workspace-moved")
	if code != 0 || !strings.Contains(out, "[workspace-moved] passed") {
		t.Errorf("exit %d, want 0 and [workspace-moved] passed:\n%s", code, out)
	}
}

func TestVerifyInstall(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "install")
	if code != 0 || !strings.Contains(out, "[install] passed") {
		t.Errorf("exit %d, want 0 and [install] passed:\n%s", code, out)
	}
}

func TestVerifyStats(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "stats")
	if code != 0 || !strings.Contains(out, "[stats] passed") {
		t.Errorf("exit %d, want 0 and [stats] passed:\n%s", code, out)
	}
}

func TestVerifyBack(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "back")
	if code != 0 || !strings.Contains(out, "[back] passed") {
		t.Errorf("exit %d, want 0 and [back] passed:\n%s", code, out)
	}
}

func TestVerifyLessons(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "lessons")
	if code != 0 || !strings.Contains(out, "[lessons] passed") {
		t.Errorf("exit %d, want 0 and [lessons] passed:\n%s", code, out)
	}
}

func TestVerifyHarnessChain(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "harness-chain")
	if code != 0 || !strings.Contains(out, "[harness-chain] passed") {
		t.Errorf("exit %d, want 0 and [harness-chain] passed:\n%s", code, out)
	}
}

func TestVerifyAgyHarness(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "agy-harness")
	if code != 0 || !strings.Contains(out, "[agy-harness] passed") {
		t.Errorf("exit %d, want 0 and [agy-harness] passed:\n%s", code, out)
	}
}

func TestVerifyBoardConfig(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "board-config")
	if code != 0 || !strings.Contains(out, "[board-config] passed") {
		t.Errorf("exit %d, want 0 and [board-config] passed:\n%s", code, out)
	}
}

func TestVerifyBoardsSymlink(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "boards-symlink")
	if code != 0 || !strings.Contains(out, "[boards-symlink] passed") {
		t.Errorf("exit %d, want 0 and [boards-symlink] passed:\n%s", code, out)
	}
}

func TestVerifyKeepAndCleanup(t *testing.T) {
	needScenarios(t)
	run := func(tmp string, args ...string) string {
		out, code := verify(t, []string{"TMPDIR=" + tmp}, args...)
		if code != 0 {
			t.Fatalf("%q: exit %d, want 0", args, code)
		}
		return out
	}

	tmp := t.TempDir()
	run(tmp, "--scenario", "local")
	wantEmpty(t, tmp)

	run(tmp, "--scenario", "local", "--scenario", "local")
	wantEmpty(t, tmp)

	out := run(tmp, "--scenario", "local", "--keep")
	kept := regexp.MustCompile(`(?m)^verify: kept (.+)$`).FindStringSubmatch(out)
	if kept == nil {
		t.Fatal("--keep printed no directory")
	}
	for _, want := range []string{"*/repo/.berimbau/board.toml", "*/repo/.git", "*/store/*"} {
		if found, err := filepath.Glob(filepath.Join(kept[1], want)); err != nil || len(found) == 0 {
			t.Errorf("the kept directory %s has no %s (%v)", kept[1], want, err)
		}
	}
}

func TestVerifyFailureIsReported(t *testing.T) {
	needScenarios(t)
	path, _ := fakeGo(t)
	tmp := t.TempDir()
	out, code := verify(t, []string{path, "TMPDIR=" + tmp})
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	for _, want := range []string{"fake go: no build today", "verify: FAIL build: go build: expected the build to pass"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output has no %q", want)
		}
	}
	if strings.Contains(out, "Traceback") {
		t.Error("the output has a traceback")
	}
	wantEmpty(t, tmp)
}

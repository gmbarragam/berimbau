// Package scripts holds the tests of the scripts in this directory.
package scripts

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

// scenarioNames returns the keys of SCENARIOS in scripts/verify, in run order.
func scenarioNames(t *testing.T) []string {
	t.Helper()
	return scenarioNamesAt(t, ".")
}

// scenarioNamesAt returns the keys of SCENARIOS of the verify script in dir.
func scenarioNamesAt(t *testing.T, dir string) []string {
	t.Helper()
	cmd := exec.Command("python3", "-c", `import runpy; print(*runpy.run_path("verify")["SCENARIOS"], sep="\n")`)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	names := strings.Fields(string(out))
	if len(names) == 0 {
		t.Fatal("found no scenarios in scripts/verify")
	}
	return names
}

func TestVerifyScenarios(t *testing.T) {
	needScenarios(t)
	for _, name := range scenarioNames(t) {
		t.Run(name, func(t *testing.T) {
			out, code := verify(t, nil, "--scenario", name)
			if code != 0 || !strings.Contains(out, "["+name+"] passed") {
				t.Errorf("exit %d, want 0 and [%s] passed:\n%s", code, name, out)
			}
		})
	}
}

// The shards of a split share no scenario and together list them all; a command line that
// would run nothing, or something else than asked, is refused. None of it builds.
func TestVerifyShardsPartition(t *testing.T) {
	path, mark := fakeGo(t)
	all := scenarioNames(t)
	for _, n := range []int{2, 3} {
		var union []string
		for k := 1; k <= n; k++ {
			out, code := verify(t, []string{path}, "--list", "--shard", fmt.Sprintf("%d/%d", k, n))
			if code != 0 {
				t.Fatalf("shard %d/%d: exit %d", k, n, code)
			}
			union = append(union, strings.Fields(out)...)
		}
		want := slices.Clone(all)
		slices.Sort(want)
		slices.Sort(union)
		if !slices.Equal(union, want) {
			t.Errorf("the %d shards list %q, want each of %q once", n, union, want)
		}
	}
	for _, args := range [][]string{
		{"--shard", "0/2"}, {"--shard", "3/2"}, {"--shard", "1/0"}, {"--shard", "x"},
		{"--shard", "1/2", "--harness", "claude"}, {"--scenario", "local", "--shard", "2/2"},
	} {
		if out, code := verify(t, []string{path}, append([]string{"--list"}, args...)...); code != 2 {
			t.Errorf("%q: exit %d, want 2:\n%s", args, code, out)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("go ran")
	}
}

func TestVerifyShardRuns(t *testing.T) {
	needScenarios(t)
	out, code := verify(t, nil, "--scenario", "local", "--scenario", "first-run", "--shard", "1/2")
	if code != 0 || !strings.Contains(out, "[local] passed") || strings.Contains(out, "first-run") {
		t.Errorf("exit %d, want 0, [local] passed and no first-run:\n%s", code, out)
	}
}

// A shard is quiet on the real binary: the build, a line per scenario that passed and the
// last line, where --verbose prints every command too.
func TestVerifyQuietShardRuns(t *testing.T) {
	needScenarios(t)
	quiet, code := verify(t, nil, "--shard", "1/40")
	if code != 0 || !strings.Contains(quiet, "] passed\n") || strings.Contains(quiet, "$ berimbau") {
		t.Errorf("exit %d, want 0, passed lines and no command of a scenario:\n%s", code, quiet)
	}
	full, code := verify(t, nil, "--shard", "1/40", "--verbose")
	if code != 0 || !strings.Contains(full, "$ berimbau") {
		t.Errorf("--verbose: exit %d, want 0 and the commands:\n%s", code, full)
	}
	t.Logf("bytes printed: quiet %d, --verbose %d", len(quiet), len(full))
}

var scenarioEntry = regexp.MustCompile(`^    "([a-z0-9.-]+)": [a-z0-9_]+,$`)

// One entry per line, each with its comma, lets git merge two added scenarios.
func TestScenariosOnePerLine(t *testing.T) {
	_, rest, ok := strings.Cut(readFile(t, "verify"), "\nSCENARIOS = {\n")
	block, _, closed := strings.Cut(rest, "\n}\n")
	if !ok || !closed || block == "" {
		t.Fatal("scripts/verify has no SCENARIOS block of one entry per line")
	}
	var names []string
	seen := map[string]bool{}
	for _, line := range strings.Split(block, "\n") {
		m := scenarioEntry.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("SCENARIOS line %q is not `    \"name\": function,`", line)
			continue
		}
		// Python drops a repeated key without a word.
		if seen[m[1]] {
			t.Errorf("SCENARIOS names %q twice", m[1])
		}
		seen[m[1]] = true
		names = append(names, m[1])
	}
	if want := scenarioNames(t); !slices.Equal(names, want) {
		t.Errorf("SCENARIOS lines name %q, python reads %q", names, want)
	}
}

var helpParagraph = regexp.MustCompile(`(?m)^  ([a-z0-9.-]+)\s`)

func TestHelpDescribesEveryScenarioInOrder(t *testing.T) {
	help, err := exec.Command("python3", "-c", `import runpy; print(runpy.run_path("verify")["HELP"])`).Output()
	if err != nil {
		t.Fatalf("python3: %v", err)
	}
	_, rest, ok := strings.Cut(string(help), "\nscenarios:\n")
	section, _, closed := strings.Cut(rest, "\n--harness NAME")
	if !ok || !closed {
		t.Fatal("HELP has no section between scenarios: and --harness NAME")
	}
	var got []string
	for _, m := range helpParagraph.FindAllStringSubmatch(section, -1) {
		got = append(got, m[1])
	}
	if want := scenarioNames(t); !slices.Equal(got, want) {
		t.Errorf("HELP paragraphs:\n%q\nSCENARIOS:\n%q", got, want)
	}
}

// Two branches that each add a scenario, at different places, merge with no conflict.
func TestTwoAddedScenariosMergeClean(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "scripts")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, env
		out, err := cmd.CombinedOutput()
		t.Logf("$ git %s\n%s", strings.Join(args, " "), out)
		if err != nil {
			t.Fatalf("git %q: %v", args, err)
		}
		return string(out)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	script := readFile(t, "verify")
	names := scenarioNames(t)
	if len(names) < 8 {
		t.Fatalf("%d scenarios: too few to pick two far apart", len(names))
	}
	write("verify", script)
	write("verify_test.go", readFile(t, "verify_test.go"))
	git("init", "-q", "-b", "base")
	git("config", "user.name", "test")
	git("config", "user.email", "test@example.com")
	git("config", "commit.gpgsign", "false")
	git("add", "scripts")
	git("commit", "-q", "-m", "base")

	// insert puts text before the first match of pattern after the mark from.
	insert := func(src, from, pattern, text string) string {
		t.Helper()
		start := strings.Index(src, from)
		if start < 0 {
			t.Fatalf("no %q in scripts/verify", from)
		}
		at := regexp.MustCompile(pattern).FindStringIndex(src[start:])
		if at == nil {
			t.Fatalf("no anchor %q after %q in scripts/verify", pattern, from)
		}
		i := start + at[0]
		return src[:i] + text + src[i:]
	}
	add := func(dummy, neighbour string) {
		t.Helper()
		entry := regexp.MustCompile(`(?m)^    "` + neighbour + `": ([a-z0-9_]+),$`).FindStringSubmatch(script)
		if entry == nil {
			t.Fatalf("SCENARIOS has no line for %q", neighbour)
		}
		function := strings.ReplaceAll(dummy, "-", "_")
		src := insert(script, "", `(?m)^def `+entry[1]+`\(`, "def "+function+"(world):\n    pass\n\n\n")
		src = insert(src, "\nSCENARIOS = {\n", `(?m)^    "`+neighbour+`":`, `    "`+dummy+`": `+function+",\n")
		src = insert(src, "\nscenarios:\n", `(?m)^  `+neighbour+`\s`, "  "+dummy+"  a dummy scenario.\n\n")
		git("checkout", "-q", "-b", dummy, "base")
		write("verify", src)
		git("commit", "-q", "-a", "-m", "add "+dummy)
		git("show", "--stat", "--format=%s", "HEAD")
	}
	first, second := 2, len(names)-5
	add("dummy-a", names[first])
	add("dummy-b", names[second])

	git("checkout", "-q", "dummy-a")
	git("merge", "--no-edit", "dummy-b")
	if left := git("ls-files", "--unmerged"); left != "" {
		t.Errorf("unmerged files:\n%s", left)
	}
	git("diff", "--exit-code", "base", "HEAD", "--", "scripts/verify_test.go")

	want := slices.Insert(slices.Clone(names), second, "dummy-b")
	want = slices.Insert(want, first, "dummy-a")
	if got := scenarioNamesAt(t, dir); !slices.Equal(got, want) {
		t.Errorf("merged SCENARIOS %q, want %q", got, want)
	}
	cmd := exec.Command("python3", "verify", "--help")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	t.Logf("$ python3 verify --help\n%s", out)
	if err != nil {
		t.Fatalf("merged verify --help: %v", err)
	}
	for _, dummy := range []string{"dummy-a", "dummy-b"} {
		if !strings.Contains(string(out), "\n  "+dummy+"  a dummy scenario.\n") {
			t.Errorf("merged --help does not describe %s", dummy)
		}
	}
}

func TestVerifyHelp(t *testing.T) {
	out, code := verify(t, nil, "--help")
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	for _, want := range append(scenarioNames(t), "--keep", "#34") {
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
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(got) != 3 || got[0] != got[2] || got[1] != "serve" {
		t.Errorf("chosen names:\n%s\nwant the SCENARIOS line, serve, the SCENARIOS line", out)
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
		{[]string{"--sandbox", "ai-jail"}, "--sandbox goes with --harness"},
		{[]string{"--harness", "claude", "--sandbox", "firejail"}, "'firejail'"},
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

// --sandbox puts the key in the frontmatter of every .md agent and check of the board, and
// in nothing else there.
func TestVerifySandboxKeyGoesIntoAgentsAndChecks(t *testing.T) {
	board := t.TempDir()
	const md = "---\nharness: claude\n---\nwork\n"
	for _, name := range []string{"agents/a.md", "checks/c.md", "checks/c.sh"} {
		path := filepath.Join(board, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("python3", "-c",
		`import runpy, sys; runpy.run_path("verify")["add_sandbox"](sys.argv[1], "ai-jail")`, board).CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	wrapped := strings.Replace(md, "---\n", "---\nsandbox: ai-jail\n", 1)
	for name, want := range map[string]string{"agents/a.md": wrapped, "checks/c.md": wrapped, "checks/c.sh": md} {
		if got := readFile(t, filepath.Join(board, name)); got != want {
			t.Errorf("%s:\n%q\nwant\n%q", name, got, want)
		}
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

	out, code := verify(t, env, "--verbose")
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
	names := scenarioNames(t)
	for _, name := range names {
		if !strings.Contains(out, "["+name+"] passed") {
			t.Errorf("the bare run has no [%s] passed", name)
		}
	}
	final := "verify: passed: " + strings.Join(names, ", ")
	if !strings.Contains(out, "\n"+final+"\n") {
		t.Errorf("the transcript has no %q", final)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != content {
		t.Errorf("the sentinel config changed: %q, %v", got, err)
	}
	for _, dir := range bogus {
		wantEmpty(t, dir)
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

package scripts

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The CI workflow is read as text: the module has no YAML dependency.
const workflow = "../.github/workflows/ci.yml"

// lines returns the lines of a file that are neither blank nor a comment.
func lines(t *testing.T, path string) []string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(string(text), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			out = append(out, strings.TrimRight(line, " \t\r"))
		}
	}
	return out
}

// keys returns the lines of the workflow without indentation and list dashes.
func keys(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, line := range lines(t, workflow) {
		out = append(out, strings.TrimPrefix(strings.TrimSpace(line), "- "))
	}
	return out
}

// CI runs the whole gate, the release check and the install check, the same commands a
// person runs.
func TestCIRunsTheWholeGate(t *testing.T) {
	var runs []string
	for _, line := range keys(t) {
		if strings.HasPrefix(line, "run:") {
			runs = append(runs, line)
		}
	}
	if want := []string{"run: make ${{ matrix.targets }}", `run: sh scripts/ci-gate "${{ needs.gate.result }}"`,
		"run: sh scripts/release-check",
		`run: sh scripts/template-trailer "origin/${{ github.base_ref }}" HEAD^2`,
		"run: sh scripts/install-check"}; !slices.Equal(runs, want) {
		t.Errorf("run lines %q, want %q", runs, want)
	}
}

// jobLines returns the lines of one job of the workflow, without indentation.
func jobLines(t *testing.T, name string) []string {
	t.Helper()
	all := lines(t, workflow)
	start := slices.Index(all, "  "+name+":")
	if start < 0 {
		t.Fatalf("the workflow has no %s job", name)
	}
	var job []string
	for _, line := range all[start+1:] {
		if !strings.HasPrefix(line, "    ") {
			break
		}
		job = append(job, strings.TrimSpace(line))
	}
	return job
}

// gateDryRuns returns what "make -n" prints for each part of the gate job.
func gateDryRuns(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, line := range jobLines(t, "gate") {
		if targets, ok := strings.CutPrefix(line, "targets: "); ok {
			out = append(out, dryRun(t, strings.Fields(targets)...))
		}
	}
	if len(out) == 0 {
		t.Fatal("the gate job has no targets")
	}
	return out
}

// The parts CI runs side by side run the commands of make all, no more and no fewer, and
// the verify shards among them are all the shards of one split.
func TestCIPartsAreMakeAll(t *testing.T) {
	var shards []string
	commands := func(out string) []string {
		var cmds []string
		for _, fields := range recipeLines(out) {
			if i := slices.Index(fields, "--shard"); i >= 0 && i+1 < len(fields) {
				shards = append(shards, fields[i+1])
				fields = slices.Delete(fields, i, i+2)
			}
			cmds = append(cmds, strings.Join(fields, " "))
		}
		return cmds
	}
	all := commands(dryRun(t, "all"))
	if len(shards) != 0 {
		t.Fatalf("make -n all runs shards %q", shards)
	}
	var parts []string
	for _, out := range gateDryRuns(t) {
		parts = append(parts, commands(out)...)
	}
	for _, c := range all {
		if !slices.Contains(parts, c) {
			t.Errorf("make all runs %q, no part of the gate does", c)
		}
	}
	for _, c := range parts {
		if !slices.Contains(all, c) {
			t.Errorf("a part of the gate runs %q, make all does not", c)
		}
	}
	var want []string
	for k := 1; k <= len(shards); k++ {
		want = append(want, fmt.Sprintf("%d/%d", k, len(shards)))
	}
	slices.Sort(shards)
	if !slices.Equal(shards, want) {
		t.Errorf("the parts run verify shards %q, want %q", shards, want)
	}
	t.Logf("make -n all:\n%s\nthe parts, shards %q:\n%s", strings.Join(all, "\n"), shards, strings.Join(parts, "\n"))
}

func TestCIPartsRunEveryRule(t *testing.T) {
	parts := strings.Join(gateDryRuns(t), "\n")
	for _, e := range uncovered(ruleRows(readRepoFile(t, "AGENTS.md")), testFuncs(t, ".."), parts) {
		t.Errorf("the parts of the gate: %s", e)
	}
}

// tests is the check that decides: it waits for every part and runs whatever they did.
func TestCITestsNeedsEveryPart(t *testing.T) {
	gate, tests := jobLines(t, "gate"), jobLines(t, "tests")
	for _, want := range []string{"needs: gate", "if: ${{ always() }}"} {
		if !slices.Contains(tests, want) {
			t.Errorf("the tests job has no %q", want)
		}
	}
	if !slices.Contains(gate, "fail-fast: false") {
		t.Error("the gate job has no fail-fast: false")
	}
	// The one condition is on the step that saves the cache: no part and no run of it is
	// skipped.
	for i, line := range gate {
		save := line == "- "+saveOnMain && i+1 < len(gate) && gate[i+1] == "uses: actions/cache/save@v4"
		if !save && (strings.HasPrefix(line, "if:") || strings.HasPrefix(line, "- if:")) {
			t.Errorf("the gate job has %q", line)
		}
	}
	for _, line := range append(gate, tests...) {
		if strings.Contains(line, "continue-on-error") {
			t.Errorf("the gate has %q", line)
		}
	}
}

// gateGh is a PATH entry whose gh answers the two calls of ci-gate, the jobs of attempt 2
// of run 5 (as --jq leaves them) and the log of job 7, and fails every other one. Like the
// runner's gh, it refuses to print the log, which holds escape sequences, without
// --allow-escape-sequences; an old one has no such flag.
func gateGh(t *testing.T, jobs, log string, old bool) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"jobs": jobs, "log": log} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	refuse := `[ -n "$allow" ] || { echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2; exit 1; }`
	if old {
		refuse = `[ -z "$allow" ] || { echo "unknown flag: --allow-escape-sequences" >&2; exit 1; }`
	}
	script := "#!/bin/sh\nallow=\n" +
		"if [ \"$2\" = --allow-escape-sequences ]; then allow=1; shift; fi\n" +
		"case \"$2\" in\n" +
		"repos/o/r/actions/runs/5/attempts/2/jobs) cat '" + dir + "/jobs' ;;\n" +
		"repos/o/r/actions/jobs/7/logs) " + refuse + "; cat '" + dir + "/log' ;;\n" +
		"*) echo \"fake gh: $*\" >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCIGateVerdict(t *testing.T) {
	gate := func(t *testing.T, result, gh string) (string, int) {
		t.Helper()
		cmd := exec.Command("sh", "ci-gate", result)
		cmd.Env = append(os.Environ(), "PATH="+gh+string(os.PathListSeparator)+os.Getenv("PATH"),
			"GITHUB_REPOSITORY=o/r", "GITHUB_RUN_ID=5", "GITHUB_RUN_ATTEMPT=2")
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return string(out), cmd.ProcessState.ExitCode()
	}
	const jobs = "7 failure gate (test)\n8 success gate (check)\n9 failure release-check\n"
	const log = "2026-12-20T10:00:00.1234567Z ok\n2026-12-20T10:00:01.1234567Z \x1b[31;1m--- FAIL: TestX\x1b[0m (0.00s)\x1b[K\n"
	gh := gateGh(t, jobs, log, false)

	if out, code := gate(t, "success", gh); code != 0 || strings.Count(out, "\n") != 1 {
		t.Errorf("success: exit %d, want 0 and one line:\n%s", code, out)
	}
	for _, result := range []string{"failure", "cancelled", "skipped", ""} {
		out, code := gate(t, result, gh)
		if code != 1 {
			t.Errorf("%q: exit %d, want 1:\n%s", result, code, out)
		}
		if !strings.Contains(out, "\n--- FAIL: TestX") || !strings.Contains(out, "gate (test) ended failure") {
			t.Errorf("%q: no failing part and line:\n%s", result, out)
		}
		if strings.Contains(out, "gate (check)") || strings.Contains(out, "release-check") {
			t.Errorf("%q: names a job that is no failed part:\n%s", result, out)
		}
	}
	for name, old := range map[string]bool{"gh": false, "a gh without the flag": true} {
		out, _ := gate(t, "failure", gateGh(t, jobs, log, old))
		if !strings.Contains(out, "\n--- FAIL: TestX (0.00s)\n") || strings.Contains(out, "\x1b") {
			t.Errorf("%s: no failing line without escape sequences:\n%q", name, out)
		}
		t.Logf("%s:\n%s", name, out)
	}
	long := gateGh(t, jobs, strings.Repeat("2026-12-20T10:00:00Z --- FAIL: TestX\n", 100), false)
	if out, _ := gate(t, "failure", long); strings.Count(out, "--- FAIL") != 60 {
		t.Errorf("%d failing lines, want 60", strings.Count(out, "--- FAIL"))
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, code := gate(t, "failure", broken); code != 1 {
		t.Errorf("gh fails: exit %d, want 1:\n%s", code, out)
	}
}

const saveOnMain = "if: github.event_name == 'push' && github.ref == 'refs/heads/main'"

// The gate's build cache is its own and follows the code: a key per commit, restored from
// the latest one. setup-go's cache would be a second, stale answer. Only main saves: another
// branch restores no one else's entry, and the repository's cache is limited.
func TestCIGateCacheFollowsTheCode(t *testing.T) {
	all := keys(t)
	for _, want := range []string{"cache: false", "uses: actions/cache/restore@v4", "id: cache",
		"uses: actions/cache/save@v4", "key: ${{ steps.cache.outputs.cache-primary-key }}"} {
		if !slices.Contains(all, want) {
			t.Errorf("the workflow has no %q", want)
		}
	}
	// Restore and save name the same paths, or the saved entry is never restored.
	for _, path := range []string{"~/.cache/go-build", "~/go/pkg/mod"} {
		if n := len(slices.DeleteFunc(slices.Clone(all), func(l string) bool { return l != path })); n != 2 {
			t.Errorf("the workflow names the path %q %d times, want 2", path, n)
		}
	}
	for i, line := range all {
		if strings.HasPrefix(line, "uses: actions/cache@") {
			t.Errorf("the workflow has %q, which saves on every branch", line)
		}
		if line == "uses: actions/cache/save@v4" && all[i-1] != saveOnMain {
			t.Errorf("the save step follows %q, want %q", all[i-1], saveOnMain)
		}
	}
	i := slices.IndexFunc(all, func(l string) bool { return strings.HasPrefix(l, "key: gate-") })
	if i < 0 {
		t.Fatal("the workflow has no gate- cache key")
	}
	key := strings.TrimPrefix(all[i], "key: ")
	prefix, ok := strings.CutSuffix(key, "${{ github.sha }}")
	if !ok {
		t.Fatalf("cache key %q does not end with the commit", key)
	}
	shorter, ok := strings.CutSuffix(prefix, "${{ hashFiles('go.sum') }}-")
	if !ok {
		t.Fatalf("cache key %q has no go.sum hash before the commit", key)
	}
	for _, want := range []string{prefix, shorter} {
		if !slices.Contains(all, want) {
			t.Errorf("the workflow has no restore key %q", want)
		}
	}
}

// The template trailer is judged on pull requests only (a push to main has no base), with
// the whole history, which the merge base needs.
func TestCIChecksTheTemplateTrailerOnPullRequestsOnly(t *testing.T) {
	job := jobLines(t, "template-trailer")
	for _, want := range []string{"if: github.event_name == 'pull_request'", "fetch-depth: 0"} {
		if !slices.Contains(job, want) {
			t.Errorf("the template-trailer job has no %q: %q", want, job)
		}
	}
}

// ci.yml judges every change; release-pr.yml only keeps the release pull request;
// release.yml only publishes a tag.
func TestCIIsTheOnlyWorkflow(t *testing.T) {
	entries, err := os.ReadDir("../.github/workflows")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"ci.yml", "release-pr.yml", "release.yml"}; !slices.Equal(names, want) {
		t.Errorf("workflows %q, want %q", names, want)
	}
}

// The whole on: block is compared, so a filter or another trigger fails too.
func TestCITriggers(t *testing.T) {
	all := lines(t, workflow)
	start := slices.Index(all, "on:")
	if start < 0 {
		t.Fatal("the workflow has no on: block")
	}
	var on []string
	for _, line := range all[start+1:] {
		if !strings.HasPrefix(line, " ") {
			break
		}
		on = append(on, line)
	}
	if want := []string{"  pull_request:", "  push:", "    branches: [main]"}; !slices.Equal(on, want) {
		t.Errorf("on: has %q, want %q", on, want)
	}
}

func TestCIUsesGoFromGoMod(t *testing.T) {
	all := keys(t)
	if want := "go-version-file: go.mod"; !slices.Contains(all, want) {
		t.Errorf("the workflow has no %q", want)
	}
	for _, line := range all {
		if strings.HasPrefix(line, "go-version:") {
			t.Errorf("the workflow pins %q, want the version of go.mod", line)
		}
	}
}

// The board's check is make quick; TestQuickDiffersFromAllOnlyInRaceAndCount says how it
// differs from CI's make all.
func TestTestsCheckRunsMakeQuick(t *testing.T) {
	script := lines(t, "../.berimbau/checks/tests")
	if want := "exec make quick 2>&1"; !slices.Contains(script, want) {
		t.Errorf(".berimbau/checks/tests has no line %q", want)
	}
	for _, line := range script {
		if strings.HasPrefix(strings.TrimSpace(line), "exec make all") {
			t.Errorf(".berimbau/checks/tests has the line %q", line)
		}
	}
}

// A release publishes only what passed the release check, once per VERSION: the tag is
// created after the check, and an existing tag stops the run.
func TestReleasePublishesOnlyAfterTheReleaseCheck(t *testing.T) {
	var runs []string
	for _, line := range lines(t, "../.github/workflows/release.yml") {
		if l := strings.TrimPrefix(strings.TrimSpace(line), "- "); strings.HasPrefix(l, "run:") {
			runs = append(runs, l)
		}
	}
	want := []string{
		`run: echo "tag=v$(cat VERSION)" >> "$GITHUB_OUTPUT"`,
		`run: if git rev-parse -q --verify "refs/tags/${{ steps.version.outputs.tag }}" >/dev/null; then echo "${{ steps.version.outputs.tag }} is already released"; exit 1; fi`,
		"run: sh scripts/release-check",
		`run: git tag "${{ steps.version.outputs.tag }}" && git push origin "${{ steps.version.outputs.tag }}"`,
		"run: go run github.com/goreleaser/goreleaser/v2@v2.20.5 release --clean",
		`run: sh scripts/install-check --published "${{ needs.release.outputs.tag }}"`,
	}
	if !slices.Equal(runs, want) {
		t.Errorf("release run lines %q, want %q", runs, want)
	}
}

// After publishing, the release is installed from GitHub on Linux and macOS: the check
// waits for the release job and runs on both systems.
func TestReleaseInstallsWhatItPublished(t *testing.T) {
	var keys []string
	for _, line := range lines(t, "../.github/workflows/release.yml") {
		keys = append(keys, strings.TrimPrefix(strings.TrimSpace(line), "- "))
	}
	for _, want := range []string{"needs: release", "os: [ubuntu-24.04, ubuntu-24.04-arm, macos-15]", "tag: ${{ steps.version.outputs.tag }}"} {
		if !slices.Contains(keys, want) {
			t.Errorf("release.yml has no %q", want)
		}
	}
}

// The install check runs where people install: Linux and macOS.
func TestInstallCheckRunsOnLinuxAndMacOS(t *testing.T) {
	if want := "os: [ubuntu-24.04, ubuntu-24.04-arm, macos-15]"; !slices.Contains(keys(t), want) {
		t.Errorf("the workflow has no %q", want)
	}
}

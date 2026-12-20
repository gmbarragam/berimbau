package scripts

import (
	"os"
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
	if want := []string{"run: make all", "run: sh scripts/release-check",
		`run: sh scripts/template-trailer "origin/${{ github.base_ref }}" HEAD^2`,
		"run: sh scripts/install-check"}; !slices.Equal(runs, want) {
		t.Errorf("run lines %q, want %q", runs, want)
	}
}

// The gate's build cache is its own and follows the code: a key per commit, restored from
// the latest one. setup-go's cache would be a second, stale answer.
func TestCIGateCacheFollowsTheCode(t *testing.T) {
	all := keys(t)
	for _, want := range []string{"cache: false", "uses: actions/cache@v4", "~/.cache/go-build", "~/go/pkg/mod"} {
		if !slices.Contains(all, want) {
			t.Errorf("the workflow has no %q", want)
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
	all := lines(t, workflow)
	start := slices.Index(all, "  template-trailer:")
	if start < 0 {
		t.Fatal("the workflow has no template-trailer job")
	}
	var job []string
	for _, line := range all[start+1:] {
		if !strings.HasPrefix(line, "    ") {
			break
		}
		job = append(job, strings.TrimSpace(line))
	}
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

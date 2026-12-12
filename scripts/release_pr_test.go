package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// releasePR runs scripts/release-pr and returns its stdout and exit status.
func releasePR(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{"release-pr"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// releaseNextOutput is a file holding what release-next wrote to stdout.
func releaseNextOutput(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReleasePRPlan(t *testing.T) {
	const due = "next: 0.2.0 (since v0.1.0: 1 feat, 0 fix)\n"
	const none = "no release due: since v0.2.0: 0 feat, 0 fix\n"
	cases := []struct {
		name, next, version string
		pr                  []string
		want                string
	}{
		{"due, no PR", due, "0.1.0", nil, "open 0.2.0"},
		{"due, PR open", due, "0.1.0", []string{"12"}, "update 0.2.0 12"},
		{"just merged, not tagged, no PR", due, "0.2.0", nil, "nothing"},
		{"just merged, PR open", due, "0.2.0", []string{"12"}, "close 12"},
		{"first release is VERSION", "next: 0.1.0 (no release tag yet: VERSION is the first release)\n", "0.1.0", nil, "nothing"},
		{"none due, PR open", none, "0.2.0", []string{"12"}, "close 12"},
		{"none due, no PR", none, "0.2.0", nil, "nothing"},
		{"empty PR argument", due, "0.1.0", []string{""}, "open 0.2.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"plan", releaseNextOutput(t, c.next), c.version}, c.pr...)
			out, code := releasePR(t, "", args...)
			if code != 0 || out != c.want+"\n" {
				t.Errorf("exit %d, %q, want 0 and %q", code, out, c.want+"\n")
			}
		})
	}
}

// What it cannot read must fail the job, never close or open a pull request.
func TestReleasePRPlanRefusesWhatItCannotRead(t *testing.T) {
	const due = "next: 0.2.0 (since v0.1.0: 1 feat, 0 fix)\n"
	cases := map[string][]string{
		"empty file":         {"plan", releaseNextOutput(t, ""), "0.1.0", "12"},
		"git error":          {"plan", releaseNextOutput(t, "release-next: exit status 128\n"), "0.1.0", "12"},
		"not a version":      {"plan", releaseNextOutput(t, "next: banana\n"), "0.1.0", "12"},
		"two lines":          {"plan", releaseNextOutput(t, due+"more\n"), "0.1.0"},
		"missing file":       {"plan", filepath.Join(t.TempDir(), "absent"), "0.1.0"},
		"unknown subcommand": {"publish"},
		"too few arguments":  {"plan", releaseNextOutput(t, due)},
		"too many for body":  {"body", "x"},
		"no subcommand":      {},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			if out, code := releasePR(t, "", args...); code != 2 || out != "" {
				t.Errorf("exit %d, stdout %q, want 2 and nothing", code, out)
			}
		})
	}
}

func TestReleasePRBodyListsFeatsAndFixes(t *testing.T) {
	subjects := strings.Join([]string{"feat: a (1)", "fix(kit): b (2)", "fix!: c (3)", "docs: d (4)",
		"chore: e (5)", "release: v0.2.0 (6)", "feature: f (7)", "Merge pull request #1 (8)"}, "\n") + "\n"
	want := "- feat: a (1)\n- fix(kit): b (2)\n- fix!: c (3)\n"
	if out, code := releasePR(t, subjects, "body"); code != 0 || out != want {
		t.Errorf("exit %d, %q, want 0 and %q", code, out, want)
	}
	if out, code := releasePR(t, "", "body"); code != 0 || out != "" {
		t.Errorf("empty stdin: exit %d, %q, want 0 and nothing", code, out)
	}
}

// The workflow opens, updates and closes a pull request. Publishing stays with the person
// who merges it.
func TestReleasePRWorkflowNeverMergesOrTags(t *testing.T) {
	all := lines(t, "../.github/workflows/release-pr.yml")
	text := strings.Join(all, "\n") + "\n"
	for _, want := range []string{
		"\non:\n  push:\n    branches: [main]\n  workflow_dispatch:\npermissions:\n  contents: write\n  pull-requests: write\nconcurrency:\n  group: release-pr\njobs:\n",
		"\n          fetch-depth: 0\n",
		"scripts/release-pr plan ",
		"git push --force origin release/next\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release-pr.yml has no %q", want)
		}
	}
	for _, not := range []string{"gh pr merge", "git merge", "git tag"} {
		if strings.Contains(text, not) {
			t.Errorf("release-pr.yml has %q", not)
		}
	}
	if n := strings.Count(text, "git push"); n != 1 {
		t.Errorf("release-pr.yml pushes %d times, want only to release/next", n)
	}
	if n := strings.Count(text, "permissions:"); n != 1 {
		t.Errorf("release-pr.yml has %d permissions blocks, want 1", n)
	}
	if i := slices.IndexFunc(all, func(line string) bool {
		return strings.Contains(line, "secrets.") && !strings.Contains(line, "secrets.GITHUB_TOKEN }}")
	}); i >= 0 {
		t.Errorf("release-pr.yml uses another secret: %q", all[i])
	}
}

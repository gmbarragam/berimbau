package scripts

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// Each numbered case is the diff of a pull request merged on 2026-12-08, cut to the
// paths that decide it. Six of those sixteen were two-way doors. The named cases are
// not merged pull requests: each pins one kind of path.
func TestTwoWayDoorSortsTheMergedPullRequests(t *testing.T) {
	cases := []struct {
		pr     string
		paths  []string
		oneway []string
	}{
		{"#37", []string{"internal/contract/contract.go", "internal/contract/contract_test.go", "internal/event/event.go",
			"internal/eventlog/eventlog.go", "internal/state/state.go", "internal/store/cached.go", "internal/engine/act.go"},
			[]string{"internal/contract/contract.go", "internal/event/event.go", "internal/eventlog/eventlog.go",
				"internal/state/state.go", "internal/store/cached.go"}},
		{"#38", []string{".berimbau/checks/tests"}, []string{".berimbau/checks/tests"}},
		{"#40", []string{".github/workflows/ci.yml", "scripts/ci_test.go"}, []string{".github/workflows/ci.yml"}},
		{"#45", []string{"AGENTS.md", "kit/runner/runner", "internal/engine/act.go"},
			[]string{"AGENTS.md", "kit/runner/runner"}},
		{"kit", []string{"kit/runner/embed.go", "kit/runner/runner", "kit/runner/kit_test.go", "kit/runner/testdata/bin/claude"},
			[]string{"kit/runner/embed.go", "kit/runner/runner"}},
		{"#44", []string{"CLAUDE.md", "internal/archtest/scan_test.go"}, []string{"CLAUDE.md", "internal/archtest/scan_test.go"}},
		{"#64", []string{"internal/testenv/testenv.go", "internal/testenv/state_test.go", "internal/engine/tick.go"},
			[]string{"internal/testenv/testenv.go", "internal/testenv/state_test.go"}},
		{"gate", []string{"scripts/two-way-door", "scripts/merger_test.go", "internal/archtest/imports_test.go", "internal/stamp/guard_test.go", "internal/cli/vocabulary_test.go"},
			[]string{"scripts/two-way-door", "scripts/merger_test.go", "internal/archtest/imports_test.go", "internal/stamp/guard_test.go", "internal/cli/vocabulary_test.go"}},
		{"stats counts the reverts that end the trial", []string{"internal/stats/git.go", "internal/stats/stats_test.go", "internal/cli/stats.go"},
			[]string{"internal/stats/git.go", "internal/stats/stats_test.go"}},
		{"ci gate", []string{"scripts/release-check", "scripts/install-check", "scripts/ci_test.go", ".goreleaser.yaml", "install.sh"},
			[]string{"scripts/release-check", "scripts/install-check", "scripts/ci_test.go"}},
		{"the gate's verdict", []string{"scripts/ci-gate"}, []string{"scripts/ci-gate"}},
		{"template gate", []string{"scripts/template-trailer", "scripts/template_trailer_test.go", "README.md"},
			[]string{"scripts/template-trailer", "scripts/template_trailer_test.go"}},
		{"make gate", []string{"Makefile", "scripts/make_test.go", "README.md"},
			[]string{"Makefile", "scripts/make_test.go"}},
		{"rules file", []string{"AGENTS.md", "CLAUDE.md", "scripts/rules_test.go", "README.md"},
			[]string{"AGENTS.md", "CLAUDE.md", "scripts/rules_test.go"}},
		{"init copy", []string{"embed.go", "internal/cli/init.go"}, []string{"embed.go"}},
		{"#36", []string{"README.md", "scripts/verify", "docs/vocabulary.md"}, nil},
		{"#49", []string{"internal/state/fuzz_test.go", "internal/state/testdata/fuzz/FuzzFoldModel/consent-root-claim"}, nil},
		{"#51", []string{"internal/engine/act.go", "internal/engine/tick.go", "README.md"}, nil},
	}
	for _, c := range cases {
		cmd := exec.Command("sh", "two-way-door", "-")
		cmd.Stdin = strings.NewReader(strings.Join(c.paths, "\n") + "\n")
		out, err := cmd.Output()
		var exit *exec.ExitError
		switch {
		case err == nil && c.oneway != nil:
			t.Errorf("%s: two-way door, want one-way for %v", c.pr, c.oneway)
		case errors.As(err, &exit) && exit.ExitCode() == 1 && c.oneway == nil:
			t.Errorf("%s: one-way, want two-way door:\n%s", c.pr, out)
		case err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1):
			t.Fatalf("%s: %v", c.pr, err)
		}
		for _, p := range c.oneway {
			if !strings.Contains(string(out), p+": ") {
				t.Errorf("%s: output does not name %s:\n%s", c.pr, p, out)
			}
		}
	}
}

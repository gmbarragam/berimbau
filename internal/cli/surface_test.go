package cli

import (
	"slices"
	"testing"
)

// Surface is what scripts/freeze-release writes as cli.txt: this build must take every line.
func TestSurfaceIsTakenAndComplete(t *testing.T) {
	lines := Surface()
	if missing := missingSurface(lines, nil); len(missing) > 0 {
		t.Errorf("Surface lists what this build does not take: %q", missing)
	}
	for _, want := range []string{"init --repo", "init --repo-test", "add --repo", "copy-store", "service status --json", "help search --all"} {
		if !slices.Contains(lines, want) {
			t.Errorf("Surface has no %q", want)
		}
	}
	for name := range commands {
		if !slices.Contains(lines, name) {
			t.Errorf("Surface has no command %q", name)
		}
	}
	for name := range ownCommands {
		if !slices.Contains(lines, name) {
			t.Errorf("Surface has no command %q", name)
		}
	}
}

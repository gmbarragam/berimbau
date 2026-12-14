package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestStatusShowsCapacity: status says used/wip with no cards, with cards, with
// --mine and when board.toml does not load.
func TestStatusShowsCapacity(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	check := func(when, text string, cards int, args ...string) {
		t.Helper()
		args = append([]string{"status"}, args...)
		out, errOut, code := p.run(args...)
		first, _, _ := strings.Cut(out, "\n")
		if code != 0 || !strings.HasSuffix(first, text) {
			t.Fatalf("%s: %v exit %d\n%s%s", when, args, code, out, errOut)
		}
		var got struct {
			Cards     []card
			Used, WIP *int
		}
		p.ok(&got, args...)
		if got.Used == nil || got.WIP == nil || *got.Used != 0 || *got.WIP != 1 || len(got.Cards) != cards {
			t.Fatalf("%s: %v --json = %+v", when, args, got)
		}
	}
	check("empty board", "no cards (wip 0/1)", 0)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	check("one card", "1 queued (wip 0/1)", 1)
	check("not taken", "no cards (wip 0/1)", 0, "--mine")
	write(t, filepath.Join(p.root, ".berimbau", "board.toml"), "not toml [", 0o644)
	check("broken board", "1 queued (wip 0/1)", 1)
}

package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// TestStatusShowsWeightless: the cards running at weight 0 are counted apart from wip,
// and only when there are some; --mine counts them all.
func TestStatusShowsWeightless(t *testing.T) {
	const steps = "workspace = \".berimbau/ws\"\n" +
		"[[step]]\nid = \"work\"\nagents = [{ name = \"wait\" }]\n" +
		"[[step]]\nid = \"free\"\nweight = 0\nagents = [{ name = \"wait\" }]\n"
	out := t.TempDir()
	p := newProject(t, steps, map[string]string{
		"agents/wait": "while [ ! -f '" + out + "/go' ]; do sleep 0.02; done",
		"ws":          "if [ \"$1\" = prepare ]; then mkdir -p '" + out + "'/\"$2\" && echo '" + out + "'/\"$2\"; fi",
	})
	p.run("update", "--yes")
	check := func(suffix string, used int, weightless any, args ...string) {
		t.Helper()
		args = append([]string{"status"}, args...)
		text, errOut, code := p.run(args...)
		first, _, _ := strings.Cut(text, "\n")
		if code != 0 || !strings.HasSuffix(first, suffix) {
			t.Fatalf("%v exit %d, want a first line ending %q\n%s%s", args, code, suffix, text, errOut)
		}
		got := map[string]any{}
		p.ok(&got, args...)
		if got["used"] != float64(used) || got["weightless"] != weightless {
			t.Fatalf("%v --json: used %v, weightless %v; want %d and %v", args, got["used"], got["weightless"], used, weightless)
		}
	}
	check("(wip 0/1)", 0, nil)
	var heavy, free card
	p.ok(&heavy, "add", "a build")
	p.ok(&free, "add", "--no-take", "a merge")
	p.run("move", free.ID, "free")
	p.run("take", free.ID)
	p.run("tick")
	check("(wip 1/1, 1 at weight 0)", 1, 1.0)
	check("(wip 1/1, 1 at weight 0)", 1, 1.0, "--mine")

	// Both runs end before the project goes away.
	write(t, filepath.Join(out, "go"), "", 0o644)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		p.run("tick")
		text, _, _ := p.run("status")
		if strings.Contains(text, "2 done") {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the cards are not done:\n%s", text)
		}
	}
}

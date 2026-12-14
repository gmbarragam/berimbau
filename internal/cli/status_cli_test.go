package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStatusCommandOffATerminal: status writes no escape code to a buffer, with NO_COLOR
// or without; --done parses and an unknown flag still fails.
func TestStatusCommandOffATerminal(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	p.ok(&c, "cancel", c.ID)
	check := func(args ...string) string {
		t.Helper()
		out, errOut, code := p.run(args...)
		if code != 0 || strings.ContainsRune(out, '\x1b') {
			t.Fatalf("berimbau %v: exit %d\n%q\n%s", args, code, out, errOut)
		}
		return out
	}
	if out := check("status"); strings.Contains(out, "a card") || !strings.Contains(out, "1 cancelled hidden") {
		t.Errorf("status:\n%s", out)
	}
	if out := check("status", "--done"); !strings.Contains(out, "a card") || strings.Contains(out, "hidden") {
		t.Errorf("status --done:\n%s", out)
	}
	t.Setenv("NO_COLOR", "1")
	check("status", "--done")
	if _, errOut, code := p.run("status", "--bogus"); code != 1 || !strings.Contains(errOut, "flag provided but not defined") {
		t.Errorf("status --bogus: exit %d, %q", code, errOut)
	}
}

// TestStatusAllSummarizesEachBoard: status --all prints one summary line under each
// board's path, and a board that does not read keeps the other's.
func TestStatusAllSummarizesEachBoard(t *testing.T) {
	rs := two(t)
	summary := func(r *repo) string { return r.root + "\n" + filepath.Base(r.root) + " · 1 " }
	out := rs[0].ok("status", "--all")
	if !strings.Contains(out, summary(rs[0])) || !strings.Contains(out, summary(rs[1])) || strings.Count(out, "(wip 0/1)\n") != 3 {
		t.Fatalf("status --all:\n%s", out)
	}
	if err := os.WriteFile(filepath.Join(rs[1].root, ".berimbau", "board.toml"), []byte("not toml ["), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code := rs[0].run("status", "--all")
	if code != 1 || !strings.Contains(out, summary(rs[0])) || !strings.Contains(out, rs[1].root+": error:") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

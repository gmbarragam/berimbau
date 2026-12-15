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

// hiddenCommand is the arguments of the command status's "hidden:" line names.
func hiddenCommand(t *testing.T, out string) []string {
	t.Helper()
	_, rest, found := strings.Cut(out, "hidden: berimbau ")
	if !found {
		t.Fatalf("no hidden line:\n%s", out)
	}
	line, _, _ := strings.Cut(rest, "\n")
	return strings.Fields(line)
}

// TestStatusHiddenLineNamesACommandThatShowsIt: the command status names for its hidden
// cards lists them; a board with no finished card names none.
func TestStatusHiddenLineNamesACommandThatShowsIt(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "an abandoned card")
	for _, args := range [][]string{{"status"}, {"status", "--closed"}} {
		if out, errOut, code := p.run(args...); code != 0 || strings.Contains(out, "hidden") {
			t.Fatalf("berimbau %v with nothing finished: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	p.ok(&c, "cancel", c.ID)
	out, errOut, code := p.run("status")
	if code != 0 {
		t.Fatalf("status: exit %d\n%s", code, errOut)
	}
	args := hiddenCommand(t, out)
	out, errOut, code = p.run(args...)
	if code != 0 || !strings.Contains(out, "an abandoned card") || strings.Contains(out, "hidden") {
		t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
	}
}

// TestStatusMineHiddenLineKeepsMine: under --mine the named command lists the cards that
// were counted and no others.
func TestStatusMineHiddenLineKeepsMine(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var mine, other card
	p.ok(&mine, "add", "taken here")
	p.ok(&other, "add", "--no-take", "never taken")
	p.ok(&mine, "cancel", mine.ID)
	p.ok(&other, "cancel", other.ID)
	out, errOut, code := p.run("status", "--mine")
	if code != 0 || !strings.Contains(out, "1 cancelled hidden: berimbau status --mine --closed\n") {
		t.Fatalf("status --mine: exit %d\n%s%s", code, out, errOut)
	}
	args := hiddenCommand(t, out)
	out, errOut, code = p.run(args...)
	if code != 0 || !strings.Contains(out, "taken here") || strings.Contains(out, "never taken") {
		t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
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

package scripts

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// summary runs scripts/trace-summary on dir and returns stdout, stderr and the exit code.
func summary(t *testing.T, dir string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command("python3", "trace-summary", dir)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		code = ee.ExitCode()
	default:
		t.Fatalf("python3 trace-summary: %v", err)
	}
	return out.String(), errb.String(), code
}

// row is the fields of the line that starts with name.
func row(t *testing.T, out, name string) []string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 5 && f[0] == name {
			return f
		}
	}
	t.Fatalf("no row %q in:\n%s", name, out)
	return nil
}

const fixture = "testdata/trace-summary"

func TestTraceSummaryCounts(t *testing.T) {
	out, _, code := summary(t, fixture)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for name, want := range map[string][]string{
		"command":           {"command", "1", "1.000", "0.200", "20.0"},
		"act.launch":        {"act.launch", "1", "0.300", "0.200", "66.7"},
		"store.above.list":  {"store.above.list", "1", "0.100", "0.100", "100.0"},
		"sleep":             {"sleep", "1", "0.500", "0.500", "100.0"},
		"lock.held.project": {"lock.held.project", "1", "0.700", "0.700", "100.0"},
	} {
		if got := row(t, out, name); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("row %s = %v, want %v", name, got, want)
		}
	}
	lines := strings.Split(out, "\n")
	if !strings.HasPrefix(lines[0], "name") || !strings.HasPrefix(lines[1], "command") || !strings.HasPrefix(lines[2], "tick") {
		t.Errorf("not longest total first:\n%s", out)
	}
}

// The tick's children overlap (the lock is held through both acts): its self time is its
// duration minus their union, not their sum.
func TestTraceSummarySelfTimeOverlap(t *testing.T) {
	out, _, _ := summary(t, fixture)
	if got := row(t, out, "tick"); got[3] != "0.100" || got[4] != "12.5" {
		t.Errorf("tick row = %v, want self 0.100 (12.5%%): a sum of children would give a negative", got)
	}
}

func TestTraceSummaryUnexplained(t *testing.T) {
	out, _, _ := summary(t, fixture)
	for _, want := range []string{"unexplained: command 20% of 1.000", "unexplained: sleep 100% of 0.500"} {
		if !strings.Contains(out, want) {
			t.Errorf("no line %q in:\n%s", want, out)
		}
	}
}

// store.above.list is in the second file and its parent in the first: one process.
func TestTraceSummaryJoinsFilesOfOneProc(t *testing.T) {
	out, _, _ := summary(t, fixture)
	if got := row(t, out, "act.launch"); got[3] != "0.200" {
		t.Errorf("act.launch self = %s, want 0.200 (its child is in the other file)", got[3])
	}
}

func TestTraceSummaryCutLastLine(t *testing.T) {
	out, errb, code := summary(t, fixture)
	if code != 0 || !strings.Contains(errb, "2-p1-next.jsonl") || !strings.Contains(errb, "last line") {
		t.Errorf("exit %d, stderr %q: want a note on the cut line of the second file", code, errb)
	}
	if strings.Contains(out, "git") {
		t.Errorf("the cut span was counted:\n%s", out)
	}
}

func TestTraceSummaryEmptyDir(t *testing.T) {
	out, _, code := summary(t, t.TempDir())
	if code != 0 || strings.TrimSpace(out) != "name  count  total  self  self%" {
		t.Errorf("exit %d, out %q: want only the header", code, out)
	}
}

func TestTraceSummaryMissingDir(t *testing.T) {
	dir := t.TempDir() + "/gone"
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("dir exists")
	}
	if _, errb, code := summary(t, dir); code != 2 || errb == "" {
		t.Errorf("exit %d, stderr %q, want 2 with a message", code, errb)
	}
}

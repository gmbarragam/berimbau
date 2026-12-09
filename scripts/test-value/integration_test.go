package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	tinyPkg = "./testdata/tiny"
	tinyGo  = "testdata/tiny/tiny.go"
)

func runTool(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// rows splits the TSV part of a report into cells.
func rows(out string) [][]string {
	head, _, _ := strings.Cut(out, "\n\n")
	var rs [][]string
	for _, l := range strings.Split(head, "\n")[1:] {
		rs = append(rs, strings.Split(l, "\t"))
	}
	return rs
}

func section(out, heading string) []string {
	_, rest, ok := strings.Cut(out, "# "+heading+"\n")
	if !ok {
		return nil
	}
	body, _, _ := strings.Cut(rest, "\n\n")
	body = strings.TrimSpace(body)
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

func skipShort(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real go test")
	}
}

func TestTinyPackageReport(t *testing.T) {
	skipShort(t)
	code, out, errOut := runTool(t, tinyPkg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	uniqueByAbs := 0
	for _, r := range rows(out) {
		if r[3] == "killed" && r[4] == "TestAbsNegative" {
			uniqueByAbs++
		}
		if strings.Contains(r[4], "TestUseless") {
			t.Errorf("TestUseless killed %v", r)
		}
	}
	if uniqueByAbs == 0 {
		t.Errorf("TestAbsNegative kills nothing alone:\n%s", out)
	}
	if got, want := section(out, "per test"), []string{"TestAbsNegative\t1\t1", "TestUseless\t0\t0"}; strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("per test %q, want %q", got, want)
	}
	if got := section(out, "zero unique kills"); strings.Join(got, "|") != "TestUseless" {
		t.Errorf("zero unique kills %q", got)
	}
	if len(section(out, "survivors")) == 0 {
		t.Errorf("no survivor:\n%s", out)
	}
}

func TestTinyLeavesCheckoutUntouched(t *testing.T) {
	skipShort(t)
	before, err := os.ReadFile(tinyGo)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runTool(t, "--sample", "3", tinyPkg); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	after, err := os.ReadFile(tinyGo)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Error("tiny.go changed")
	}
}

func TestRedBaselineAborts(t *testing.T) {
	skipShort(t)
	code, out, errOut := runTool(t, "./testdata/red")
	if code != 1 || out != "" || !strings.Contains(errOut, "TestAlwaysRed") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestTimeoutIsKilledByNoTest(t *testing.T) {
	skipShort(t)
	var mu sync.Mutex
	var pids []int
	startedPID = func(pid int) { mu.Lock(); pids = append(pids, pid); mu.Unlock() }
	defer func() { startedPID = nil }()

	code, out, errOut := runTool(t, "--timeout", "3s", "./testdata/loop")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	hung := false
	for _, r := range rows(out) {
		if r[3] == "killed" && r[4] == "" {
			hung = true
		}
	}
	if !hung {
		t.Errorf("no mutant was killed by timeout:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(pids) < 2 {
		t.Fatalf("pids %v", pids)
	}
	for _, pid := range pids {
		if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
			t.Errorf("process group %d is still there: %v", pid, err)
		}
	}
}

func TestUsageErrors(t *testing.T) {
	startedPID = func(pid int) { t.Errorf("ran go test (pid %d)", pid) }
	defer func() { startedPID = nil }()
	for _, args := range [][]string{
		{},
		{tinyPkg, "./testdata/red"},
		{"--sample", "-1", tinyPkg},
		{"--bogus", tinyPkg},
	} {
		code, out, errOut := runTool(t, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

func TestNotViableSkipped(t *testing.T) {
	skipShort(t)
	r, err := newRunner(tinyPkg, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	src := r.sources[tinyGo]
	at := bytes.Index(src, []byte("-n"))
	m := Mutant{ID: 1, File: tinyGo, Line: 8, Operator: "test", Start: at, End: at + 2, Text: `"x"`}
	res := r.runMutant(context.Background(), m)
	if res.Status != "notviable" || len(res.KilledBy) != 0 {
		t.Fatalf("got %+v", res)
	}
	s := summarize([]Result{res}, []string{"TestAbsNegative"})
	if len(s.Survivors) != 0 || s.PerTest[0].Kills != 0 {
		t.Errorf("counted: %+v", s)
	}
}

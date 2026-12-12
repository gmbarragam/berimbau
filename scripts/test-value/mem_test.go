package main

import (
	"strings"
	"sync"
	"testing"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"1073741824": 1 << 30,
		"1G":         1 << 30,
		"1GiB":       1 << 30,
		"64M":        64 << 20,
		"64MiB":      64 << 20,
		"512K":       512 << 10,
	} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-5", "1.5G", "G", "1x", "abc"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) = %d, want an error", in, got)
		}
	}
}

func TestWriteReportSplit(t *testing.T) {
	m := func(id int, line int, op string) Mutant {
		return Mutant{ID: id, File: "p/a.go", Line: line, Operator: op}
	}
	results := []Result{
		{Mutant: m(1, 3, "eq-flip"), Status: "killed", KilledBy: []string{"TestA"}},
		{Mutant: m(2, 4, "cmp-flip"), Status: "survived"},
		{Mutant: m(3, 5, "bool-lit"), Status: "memory"},
		{Mutant: m(4, 6, "zero-return"), Status: "interrupted"},
	}
	all := []string{"TestA", "TestB"}
	s := summarize(results, all)
	if len(s.Survivors) != 1 || s.Survivors[0].ID != 2 {
		t.Errorf("survivors %+v", s.Survivors)
	}
	if got := strings.Join(s.ZeroUnique, ","); got != "TestB" {
		t.Errorf("zero unique %q", got)
	}
	want := "id\tfile:line\toperator\tstatus\tkilled_by\n" +
		"1\tp/a.go:3\teq-flip\tkilled\tTestA\n" +
		"2\tp/a.go:4\tcmp-flip\tsurvived\t\n" +
		"3\tp/a.go:5\tbool-lit\tmemory\t\n" +
		"4\tp/a.go:6\tzero-return\tinterrupted\t\n" +
		"\n# per test\nTestA\t1\t1\nTestB\t0\t0\n" +
		"\n# survivors\np/a.go:4\tcmp-flip\n" +
		"\n# zero unique kills\nTestB\n"
	var one, split strings.Builder
	writeReport(&one, results, s)
	writeHeader(&split)
	for _, r := range results {
		writeRow(&split, r)
	}
	writeSummary(&split, results, s)
	if one.String() != want || split.String() != want {
		t.Errorf("one call:\n%q\nsplit:\n%q\nwant:\n%q", one.String(), split.String(), want)
	}
}

// hogRun runs the tool on the hog package under a 256 MiB cap (the group
// counts go and its compiler too, which alone pass 100 MiB; the hog's own
// ceiling is 512 MiB, so a broken cap cannot hurt the machine; it grows at a
// bounded rate, so the overshoot does not depend on how fast the machine is)
// and returns its report, the peak group size the watcher saw and the pids it
// started.
func hogRun(t *testing.T) (out string, peak int64, pids []int) {
	t.Helper()
	skipShort(t)
	var mu sync.Mutex
	startedPID = func(pid int) { mu.Lock(); pids = append(pids, pid); mu.Unlock() }
	peakRSS = func(n int64) {
		mu.Lock()
		peak = max(peak, n)
		mu.Unlock()
	}
	defer func() { startedPID, peakRSS = nil, nil }()
	code, out, errOut := runTool(t, "--max-mem", "256M", "./testdata/hog")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	mu.Lock()
	defer mu.Unlock()
	return out, peak, append([]int(nil), pids...)
}

func TestMemoryCapKillsRunaway(t *testing.T) {
	if !memCapSupported {
		t.Skip("no memory cap on this platform")
	}
	out, _, pids := hogRun(t)
	mem, other := 0, 0
	for _, r := range rows(out) {
		switch {
		case r[3] == "memory":
			mem++
			if r[4] != "" {
				t.Errorf("memory row names a test: %v", r)
			}
		default:
			other++
		}
	}
	if mem == 0 {
		t.Errorf("no mutant hit the cap:\n%s", out)
	}
	if other == 0 {
		t.Errorf("the run did not go on after the cap:\n%s", out)
	}
	for _, pid := range pids {
		waitGone(t, pid)
	}
}

func TestMemoryCapPeakStaysNearCap(t *testing.T) {
	if !memCapSupported {
		t.Skip("no memory cap on this platform")
	}
	_, peak, _ := hogRun(t)
	t.Logf("peak %d MiB", peak>>20)
	if peak == 0 {
		t.Fatal("the watcher measured nothing")
	}
	if limit := int64(256+128) << 20; peak > limit {
		t.Errorf("peak %d MiB passed %d MiB", peak>>20, limit>>20)
	}
}

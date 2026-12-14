package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	cardA = "aaaaaaaaaaaaaaaaaaaaaaaaaa"
	runA  = "bbbbbbbbbbbbbbbbbbbbbbbbbb"
	runB  = "cccccccccccccccccccccccccc"
	runC  = "dddddddddddddddddddddddddd"
)

func put(t *testing.T, dir, run, name, data string) {
	t.Helper()
	d := filepath.Join(dir, cardA, run)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, name), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// finished writes a run of step build that ran seconds and ended at second end of boot.
func finished(t *testing.T, dir, run, boot string, seconds, end int, timedOut bool) {
	t.Helper()
	put(t, dir, run, "exit.json", fmt.Sprintf(`{"timed_out":%t,"duration_ms":%d,"ended_at":"2026-12-14T03:00:00-03:00","ended_mono":{"boot":%q,"nanos":%d}}`,
		timedOut, seconds*1000, boot, end*1_000_000_000))
	put(t, dir, run, "spec.json", `{"env":["BERIMBAU_STEP=build"],"timeout_ns":1200000000000}`)
}

func use(second int, id, command string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-12-14T06:%02d:%02dZ","message":{"content":[{"type":"tool_use","id":%q,"name":"Bash","input":{"command":%q}}]}}`+"\n",
		second/60, second%60, id, command)
}

func result(second int, id string) string {
	return fmt.Sprintf(`{"type":"user","timestamp":"2026-12-14T06:%02d:%02dZ","message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`+"\n",
		second/60, second%60, id)
}

const start = `{"type":"system","subtype":"init","written_at":"2026-12-14T06:00:00Z"}` + "\n"

func report(t *testing.T, dir string) string {
	t.Helper()
	var out, errs bytes.Buffer
	if code := run([]string{"-runs", dir}, &out, &errs); code != 0 {
		t.Fatalf("exit %d: %s", code, errs.String())
	}
	return out.String()
}

func wantLines(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("the report has no %q:\n%s", w, got)
		}
	}
}

func TestEmptyRunsDirectory(t *testing.T) {
	wantLines(t, report(t, t.TempDir()), "runs: 0, timed out: 0, skipped: 0\n")
}

func TestMissingAndTornFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, runA, "stream.jsonl", start)
	put(t, dir, runB, "exit.json", `{"timed_out":tr`)
	finished(t, dir, runC, "x", 60, 100, false)
	// A system line's message is a string, and no torn line.
	put(t, dir, runC, "stream.jsonl", start+use(1, "t1", "make quick")+result(41, "t1")+
		`{"type":"system","subtype":"permission_denied","message":"no"}`+"\n"+`{"type":"assi`)
	wantLines(t, report(t, dir),
		"runs: 1, timed out: 0, skipped: 2\n",
		cardA+"/"+runA+": no exit.json",
		cardA+"/"+runB+": torn or incomplete exit.json",
		cardA+"/"+runC+": stream.jsonl has torn lines [5], ignored",
		"calls 1 (1 timed), duration median 40s max 40s",
	)
}

func TestTimedOutRun(t *testing.T) {
	dir := t.TempDir()
	finished(t, dir, runA, "x", 1200, 2000, true)
	put(t, dir, runA, "stream.jsonl", start+
		use(10, "t1", "make quick")+result(110, "t1")+
		// Two at once: their time counts once.
		use(200, "t2", "git status")+use(200, "t3", "git diff")+result(230, "t2")+result(220, "t3")+
		// Never answered: it was running when the run was stopped.
		use(900, "t4", "sh .berimbau/checks/tests"))
	wantLines(t, report(t, dir),
		"2026-12-14  runs 1, timed out 1 (100.0%)",
		"duration 20m0s, tools 7m10s, model 12m50s, in full suites 6m40s",
		"all 1: 20m0s, tools 7m10s, model 12m50s, in full suites 6m40s; full-suite calls per run, median 2 max 2",
		"alone: median 1m40s (1 calls); with other runs alive: median 0s (0 calls)",
		"full-suite calls 2: 1m40s with 0 others, 5m0s with 0 others (cut off)",
		"5m0s  Bash sh .berimbau/checks/tests",
		"calls 2 (1 timed), duration median 1m40s max 1m40s; per execution run median 2",
		"build      runs 0, median 0s, 90th 0s, max 0s; timed out 1",
	)
}

func TestBackgroundedCommandRunsUntilItsTaskEnds(t *testing.T) {
	dir := t.TempDir()
	finished(t, dir, runA, "x", 1200, 2000, false)
	put(t, dir, runA, "stream.jsonl", start+
		use(10, "t1", "make quick")+
		`{"type":"system","subtype":"task_started","task_id":"k","tool_use_id":"t1","is_backgrounded":false,"written_at":"2026-12-14T06:00:11Z"}`+"\n"+
		`{"type":"system","subtype":"task_updated","task_id":"k","patch":{"is_backgrounded":true},"written_at":"2026-12-14T06:10:10Z"}`+"\n"+
		result(610, "t1")+
		`{"type":"system","subtype":"task_updated","task_id":"k","patch":{"status":"completed"},"written_at":"2026-12-14T06:11:10Z"}`+"\n")
	wantLines(t, report(t, dir), "calls 1 (1 timed), duration median 11m0s max 11m0s")
}

func TestFullSuiteDetection(t *testing.T) {
	for _, c := range []string{
		"make", "make all", "make quick", "sh .berimbau/checks/tests", "cd /x && make quick 2>&1 | tail -30",
		"go run ./scripts/timed -- make quick", "go run ./scripts/timed --ref origin/main -- sh .berimbau/checks/tests",
		"BERIMBAU_X=1 timeout 600 make -j 4 all", "git status; make >out.log",
	} {
		if !suiteCommand(c) {
			t.Errorf("%q is a full-suite call", c)
		}
	}
	for _, c := range []string{
		"go test ./internal/x", `grep -rn "make quick" .`, "grep make Makefile", "make verify", "make test",
		"make changed", "go run ./scripts/changed",
		"cat .berimbau/checks/tests", "sh -n .berimbau/checks/tests", "go run ./scripts/timed -- go test ./...",
		"echo ok # ; make quick", "cat <<'EOF'\nmake quick\nEOF", `git commit -m "fix: x" -m "ran:
make quick"`,
	} {
		if suiteCommand(c) {
			t.Errorf("%q is not a full-suite call", c)
		}
	}
}

func TestOverlapCount(t *testing.T) {
	b := board{runs: []agentRun{
		{id: "self", boot: "x", start: 100, end: 200},
		{id: "overlapping", boot: "x", start: 150, end: 300},
		{id: "covering", boot: "x", start: 0, end: 500},
		{id: "before", boot: "x", start: 0, end: 100},
		{id: "after", boot: "x", start: 200, end: 300},
		{id: "other boot", boot: "y", start: 100, end: 200},
	}}
	if n := b.others(b.runs[0], 100, 200); n != 2 {
		t.Errorf("others alive: %d, want 2", n)
	}
	// An exit.json with no ended_mono places no run.
	if n := b.others(agentRun{id: "old"}, -100, 0); n != -1 {
		t.Errorf("others of a run with no boot: %d, want -1", n)
	}
}

func TestOnlyReads(t *testing.T) {
	dir := t.TempDir()
	finished(t, dir, runA, "x", 60, 100, false)
	before := tree(t, dir)
	report(t, dir)
	if after := tree(t, dir); after != before {
		t.Errorf("the runs directory changed:\n%s\nto\n%s", before, after)
	}
}

func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(&b, p, info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

package scripts

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeCIGh answers gh from the JSON fixtures in $FAKE_GH, applying the caller's --jq with jq,
// and logs every call. `run rerun` is refused while the file refused exists, and then run.after,
// when present, becomes the run.
const fakeCIGh = `#!/bin/sh
d=$FAKE_GH
echo "$*" >>"$d/calls"
q= prev=
for a; do
	[ "$prev" = --jq ] && q=$a
	prev=$a
done
answer() {
	[ -f "$d/$1" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
	exec jq -r "$q" "$d/$1"
}
case "$1 $2" in
"pr view") answer pr.json ;;
"run view") cat "$d/log.$4" ;;
"run rerun")
	[ -f "$d/refused" ] || exit 0
	cat "$d/refused" >&2
	[ -f "$d/run.after" ] && cp "$d/run.after" "$d/run.json"
	exit 1 ;;
"api "*)
	case "$2" in
	*/check-runs/*/annotations) answer annotations.json ;;
	*/actions/jobs/*) answer "job.${2##*/}.json" ;;
	*/actions/runs/900) answer run.json ;;
	*/actions/runs/900/attempts/*) a=${2#*/attempts/}; answer "parts.${a%%/*}.json" ;;
	esac ;;
esac
echo "fake gh: $*" >&2
exit 1
`

type ciEntry struct{ name, conclusion, job string }

type ciCase struct {
	name        string
	entries     []ciEntry
	otherHead   bool
	jobAttempt  int
	failedStep  bool
	runStatus   string // "" means completed
	runAttempt  int    // 0 means jobAttempt
	noJob       bool
	noRun       bool
	annotation  string
	refused     string
	after       string // the run after a refused rerun
	noLimit     bool
	parts       []string // the conclusions of the gate parts; "failure" also fails its step
	noParts     bool     // the parts cannot be read
	want        int
	reruns      int
	output, not []string
}

// TestCIGreen: a cut gate part or tests job is run again once and then parks; a real failure is still a
// failure.
func TestCIGreen(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("jq is not on PATH")
		}
		t.Skip("jq is not on PATH")
	}
	tests := func(c string) []ciEntry { return []ciEntry{{"tests", c, "11"}} }
	cut := tests("CANCELLED")
	// The shape GitHub gives a cut gate: the parts cancelled with no failed step, the run
	// cancelled, and tests FAILURE at its own step, `Run sh scripts/ci-gate "cancelled"`.
	gate := tests("FAILURE")
	allCut := []string{"cancelled", "cancelled", "cancelled", "cancelled"}
	oneCut := []string{"success", "cancelled", "success", "success"}
	shaped := func(c ciCase) ciCase {
		c.entries, c.failedStep = gate, true
		return c
	}
	cases := []ciCase{
		shaped(ciCase{name: "gate, all parts cut", parts: allCut, want: 75, reruns: 1,
			output: []string{"jobs gate (check) ran 1.0 min, gate (test) ran 1.0 min, gate (verify-1) ran 1.0 min, gate (verify-2) ran 1.0 min, limit 1 min"}}),
		shaped(ciCase{name: "gate, one part cut", parts: oneCut, want: 75, reruns: 1,
			output: []string{"job gate (test) ran 1.0 min, limit 1 min"}, not: []string{"gate (check)"}}),
		shaped(ciCase{name: "gate, one part timed out", parts: []string{"success", "timed_out"}, want: 75, reruns: 1}),
		shaped(ciCase{name: "gate, one cut and one failed", parts: []string{"failure", "cancelled", "success", "success"},
			want: 1, output: []string{"--- FAIL: TestOfJob11"}}),
		shaped(ciCase{name: "gate, one cut and one skipped", parts: []string{"skipped", "cancelled"}, want: 1}),
		shaped(ciCase{name: "gate, every part green", parts: []string{"success", "success"}, want: 1}),
		shaped(ciCase{name: "gate, cut twice", parts: allCut, jobAttempt: 2, want: 76,
			output: []string{"gate (verify-2) ran 1.0 min, limit 1 min, no step failed, attempt 2 of run 900"}}),
		shaped(ciCase{name: "gate, rerun going, old entry", parts: allCut, runAttempt: 2, runStatus: "in_progress", want: 75}),
		shaped(ciCase{name: "gate, rerun over, old entry", parts: allCut, runAttempt: 2, want: 75}),
		shaped(ciCase{name: "gate, parts unreadable", noParts: true, want: 75, output: []string{"cannot read the gate parts of run 900"}}),
		{name: "tests cancelled, a part failed", entries: cut, parts: []string{"failure", "cancelled"},
			want: 1, output: []string{"--- FAIL: TestOfJob31"}},
		{name: "cancelled, first attempt", entries: cut, want: 75, reruns: 1, output: []string{"run again"}},
		{name: "timed out, first attempt", entries: tests("TIMED_OUT"), want: 75, reruns: 1},
		{name: "cancelled twice", entries: cut, jobAttempt: 2, want: 76,
			output: []string{"job tests ran 10.2 min, limit 10 min, no step failed, attempt 2 of run 900", "gh run rerun 900 --failed", `berimbau back c1 "ci was cut short"`}},
		{name: "later attempt", entries: cut, jobAttempt: 3, want: 76, output: []string{"attempt 3 of run 900"}},
		{name: "failure", entries: tests("FAILURE"), want: 1, output: []string{"--- FAIL: TestOfJob11"}},
		{name: "failure with cancelled sibling job", entries: []ciEntry{{"tests", "FAILURE", "11"}, {"release-check", "CANCELLED", "22"}},
			want: 1, output: []string{"--- FAIL: TestOfJob11"}},
		{name: "cancelled, sibling job failed", entries: []ciEntry{{"tests", "CANCELLED", "11"}, {"release-check", "FAILURE", "22"}},
			want: 75, reruns: 1},
		{name: "failed step and cancelled", entries: cut, failedStep: true, want: 1, output: []string{"--- FAIL: TestOfJob11"}},
		{name: "two tests entries", entries: []ciEntry{{"tests", "FAILURE", "11"}, {"tests", "CANCELLED", "22"}},
			want: 1, output: []string{"--- FAIL: TestOfJob11"}, not: []string{"TestOfJob22"}},
		{name: "success plus cancelled entry", entries: []ciEntry{{"tests", "SUCCESS", "22"}, {"tests", "CANCELLED", "11"}},
			want: 75, reruns: 1},
		{name: "success plus cancelled entry, cut twice", entries: []ciEntry{{"tests", "CANCELLED", "11"}, {"tests", "SUCCESS", "22"}},
			jobAttempt: 2, want: 76},
		{name: "run still in progress", entries: cut, runStatus: "in_progress", want: 75},
		{name: "stale rollup", entries: cut, runAttempt: 2, want: 75},
		{name: "rerun refused", entries: cut, refused: "run 900 cannot be rerun\nmore", want: 76, reruns: 1,
			output: []string{"job tests ran 10.2 min, limit 10 min", "GitHub refused the rerun: run 900 cannot be rerun"}, not: []string{"more\n"}},
		{name: "rerun raced", entries: cut, refused: "already running", after: `{"status":"queued","run_attempt":2}`, want: 75, reruns: 1},
		{name: "job unreadable", entries: cut, noJob: true, want: 75, output: []string{"cannot read job 11"}},
		{name: "run unreadable", entries: cut, noRun: true, want: 75, output: []string{"cannot read run 900"}},
		{name: "never started", entries: cut, annotation: "The job was not started because of a spending limit",
			want: 76, output: []string{"ci never ran"}},
		{name: "no limit in workflow", entries: cut, jobAttempt: 2, noLimit: true, want: 76, output: []string{"limit unknown"}},
		{name: "push first", entries: cut, otherHead: true, want: 1, output: []string{"push first"}},
		{name: "success", entries: tests("SUCCESS"), want: 0, output: []string{"ci passed"}},
	}
	for _, c := range cases {
		t.Run(c.name, c.run)
	}
}

func (c ciCase) run(t *testing.T) {
	dir, _, head := checkRepo(t, false)
	fake := t.TempDir()
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fixture := func(name string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		put(filepath.Join(fake, name), string(b))
	}
	// Another job's limit must not be taken for the tests job's.
	limit := "    timeout-minutes: 10\n"
	if c.noLimit {
		limit = ""
	}
	put(filepath.Join(dir, ".github", "workflows", "ci.yml"),
		"jobs:\n  gate:\n    timeout-minutes: 1\n    steps:\n      - run: make\n\n  # the verdict\n  tests:\n    runs-on: x\n"+limit+"    steps:\n      - run: make\n        timeout-minutes: 3\n\n  release-check:\n    timeout-minutes: 7\n")

	if c.jobAttempt == 0 {
		c.jobAttempt = 1
	}
	if c.runAttempt == 0 {
		c.runAttempt = c.jobAttempt
	}
	if c.runStatus == "" {
		c.runStatus = "completed"
	}
	var rollup []map[string]string
	for _, e := range c.entries {
		rollup = append(rollup, map[string]string{"name": e.name, "status": "COMPLETED", "conclusion": e.conclusion,
			"detailsUrl": "https://github.com/o/r/actions/runs/900/job/" + e.job})
	}
	if c.otherHead {
		head = "0123456789abcdef0123456789abcdef01234567"
	}
	fixture("pr.json", map[string]any{"state": "OPEN", "headRefOid": head, "statusCheckRollup": rollup})
	step := "success"
	if c.failedStep {
		step = "failure"
	}
	for _, id := range []string{"11", "22"} {
		if !c.noJob {
			fixture("job."+id+".json", map[string]any{"run_id": 900, "run_attempt": c.jobAttempt, "name": "tests",
				"started_at": "2026-12-18T10:00:00Z", "completed_at": "2026-12-18T10:10:12Z",
				"steps": []map[string]string{{"conclusion": "success"}, {"conclusion": step}}})
		}
		put(filepath.Join(fake, "log."+id), "tests\tRun make all\t2026-12-18T10:00:00.0Z --- FAIL: TestOfJob"+id+"\n")
	}
	// Only the job's attempt has parts, so asking for another one reads none.
	jobs := []map[string]any{{"id": 11, "name": "tests", "conclusion": "failure"}}
	for i, conclusion := range c.parts {
		id := 31 + i
		step := conclusion // a cut part's step is cancelled, not failed
		jobs = append(jobs, map[string]any{"id": id, "name": "gate (" + []string{"check", "test", "verify-1", "verify-2"}[i] + ")",
			"conclusion": conclusion, "started_at": "2026-12-18T10:00:00Z", "completed_at": "2026-12-18T10:01:00Z",
			"steps": []map[string]string{{"conclusion": "success"}, {"conclusion": step}}})
		n := strconv.Itoa(id)
		put(filepath.Join(fake, "log."+n), "gate\tRun make\t2026-12-18T10:00:00.0Z --- FAIL: TestOfJob"+n+"\n")
	}
	if !c.noParts {
		fixture("parts."+strconv.Itoa(c.jobAttempt)+".json", map[string]any{"jobs": jobs})
	}
	if !c.noRun {
		fixture("run.json", map[string]any{"status": c.runStatus, "run_attempt": c.runAttempt})
	}
	notes := []map[string]string{}
	if c.annotation != "" {
		notes = append(notes, map[string]string{"message": c.annotation})
	}
	fixture("annotations.json", notes)
	if c.refused != "" {
		put(filepath.Join(fake, "refused"), c.refused+"\n")
	}
	if c.after != "" {
		put(filepath.Join(fake, "run.after"), c.after)
	}

	out, code := runBoardCheckWith(t, fakeCIGh, "ci-green", dir, []string{"FAKE_GH=" + fake, "BERIMBAU_CARD_ID=c1"})
	calls, err := os.ReadFile(filepath.Join(fake, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if code != c.want {
		t.Errorf("exit %d, want %d\n%s\ncalls:\n%s", code, c.want, out, calls)
	}
	if n := strings.Count(string(calls), "run rerun"); n != c.reruns || n != strings.Count(string(calls), "run rerun 900 --failed\n") {
		t.Errorf("%d reruns, want %d of `run rerun 900 --failed`:\n%s", n, c.reruns, calls)
	}
	for _, s := range c.output {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
	for _, s := range c.not {
		if strings.Contains(out, s) {
			t.Errorf("output holds %q:\n%s", s, out)
		}
	}
}

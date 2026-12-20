package scripts

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What a check's feedback keeps of its output (maxOutput in internal/engine/act.go).
const gateTail = 32 << 10

const gateSummaryMark = "gate: failed, the failing lines of every part:\n"

// The fake programs fail where a FAKE_* variable says so. Without -k, make starts no part
// after one has failed, so no part fails before the last one, test-then-rules, has started:
// its "go list" leaves the file "started", which the failing parts wait for.
const fakeGateGo = `#!/bin/sh
case "$1" in
vet)
	if [ -n "${FAKE_VET:-}" ]; then echo 'a.go:1:2: bad'; exit 1; fi ;;
list)
	: >started
	if [ "$2" = ./... ]; then printf 'a\nb\n'; else echo b; fi ;;
test)
	if [ -z "${FAKE_GO:-}" ]; then echo 'ok  	a'; exit 0; fi
	i=0
	while [ ! -e started ] && [ "$i" -lt 100 ]; do sleep 0.05; i=$((i + 1)); done
	echo '--- FAIL: TestForced (0.00s)'
	echo '    x_test.go:7: boom'
	i=1
	while [ "$i" -lt "$FAKE_GO" ]; do echo "--- FAIL: TestMore$i (0.00s)"; i=$((i + 1)); done
	echo FAIL
	exit 1 ;;
esac
`

const fakeGateGofmt = `#!/bin/sh
if [ -n "${FAKE_GOFMT:-}" ]; then echo bad.go; fi
`

// The stub verify ends last and prints more than 64 KB, after its FAIL line, so what
// the other parts and it said before is out of the tail.
const fakeGateVerify = `#!/bin/sh
i=0
while [ ! -e started ] && [ "$i" -lt 100 ]; do sleep 0.05; i=$((i + 1)); done
sleep 0.5
if [ -n "${FAKE_VERIFY:-}" ]; then echo 'verify: FAIL forced: step: expected 1, got 2'; fi
i=0
while [ "$i" -lt 1000 ]; do
	echo '[stub] padding padding padding padding padding padding padding padding'
	i=$((i + 1))
done
if [ -n "${FAKE_VERIFY:-}" ]; then exit 1; fi
`

const fakeGatePython = `import os
import time
import unittest


class Forced(unittest.TestCase):
    def test_forced(self):
        if os.environ.get("FAKE_PY"):
            for _ in range(100):
                if os.path.exists("started"):
                    break
                time.sleep(0.05)
            self.assertEqual(1, 2)
`

// quickGate runs "make quick" of the real Makefile in a tree of fakes, with env added,
// and returns its output and exit status.
func quickGate(t *testing.T, env ...string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put("Makefile", readFile(t, "../Makefile"))
	put("scripts/test-tmp", readFile(t, "test-tmp"))
	// Absent before the summary existed: the old Makefile can still run this test.
	if text, err := os.ReadFile("gate-summary"); err == nil {
		put("scripts/gate-summary", string(text))
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	put("scripts/verify", fakeGateVerify)
	put("kit/runner/test_runner.py", fakeGatePython)
	put("bin/go", fakeGateGo)
	put("bin/gofmt", fakeGateGofmt)

	cmd := makeCommand("quick")
	cmd.Dir = dir
	cmd.Env = append(cmd.Env, "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("make quick: %v", err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func lastBytes(s string, n int) string {
	return s[max(0, len(s)-n):]
}

func TestGateTailNamesEveryFailure(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		want []string
	}{
		{"go", []string{"FAKE_GO=1"}, []string{"--- FAIL: TestForced", "x_test.go:7: boom", "test-then-rules] Error"}},
		{"python", []string{"FAKE_PY=1"}, []string{"FAIL: test_forced", "AssertionError", "test-py] Error"}},
		{"verify", []string{"FAKE_VERIFY=1"}, []string{"verify: FAIL forced: step: expected 1, got 2", "verify] Error"}},
		{"gofmt", []string{"FAKE_GOFMT=1"}, []string{"bad.go"}},
		{"vet", []string{"FAKE_VET=1"}, []string{"a.go:1:2: bad"}},
		{"all-parts", []string{"FAKE_GO=500", "FAKE_PY=1", "FAKE_VERIFY=1"}, []string{
			"--- FAIL: TestForced", "FAIL: test_forced", "verify: FAIL forced",
			"test-then-rules] Error", "test-uncached] Error", "test-py] Error", "verify] Error",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, code := quickGate(t, c.env...)
			tail := lastBytes(out, gateTail)
			t.Logf("make quick printed %d bytes", len(out))
			if code == 0 {
				t.Errorf("exit 0, want a failure")
			}
			for _, want := range c.want {
				if !strings.Contains(tail, want) {
					t.Errorf("the last %d bytes have no %q", gateTail, want)
				}
			}
			if t.Failed() {
				t.Logf("the last 2000 bytes of %d:\n%s", len(out), lastBytes(out, 2000))
			}
		})
	}
}

func TestGateGreenHasNoSummary(t *testing.T) {
	out, code := quickGate(t)
	if code != 0 || strings.Contains(out, "gate: failed") {
		t.Errorf("exit %d, want 0 and no summary:\n%s", code, lastBytes(out, 4000))
	}
}

// gateSummary runs a python3 command line and returns its output and exit status.
func gateSummary(t *testing.T, args ...string) ([]byte, int) {
	t.Helper()
	cmd := exec.Command("python3", append([]string{"-I"}, args...)...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("python3: %v", err)
	}
	return out, cmd.ProcessState.ExitCode()
}

func TestGateSummaryKeepsExitStatus(t *testing.T) {
	for _, c := range []struct {
		name, script, output string
		code                 int
	}{
		{"success", "echo fine", "fine\n", 0},
		{"exit 3", "echo FAIL; exit 3", "FAIL\n" + gateSummaryMark + "FAIL\n", 3},
		{"killed", "kill -9 $$", gateSummaryMark, 137},
		{"no matching line", "printf nothing; exit 4", "nothing\n" + gateSummaryMark, 4},
		{"no output", "exit 5", gateSummaryMark, 5},
		{"invalid UTF-8", `printf '\377\376\n'; exit 6`, "\xff\xfe\n" + gateSummaryMark, 6},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, code := gateSummary(t, "gate-summary", "sh", "-c", c.script)
			if code != c.code || !bytes.Equal(out, []byte(c.output)) {
				t.Errorf("exit %d and %q, want %d and %q", code, out, c.code, c.output)
			}
		})
	}
	t.Run("the summary raises", func(t *testing.T) {
		const code = `
import runpy, sys
main = runpy.run_path("gate-summary")["main"]
def boom(output):
    raise RuntimeError("boom")
main.__globals__["summary"] = boom
sys.exit(main(["sh", "-c", "exit 7"]))
`
		out, status := gateSummary(t, "-c", code)
		if status != 7 || !strings.Contains(string(out), "summary of the failing lines raised RuntimeError('boom')") {
			t.Errorf("exit %d and %q, want 7 and one line saying the summary raised", status, out)
		}
	})
}

func TestGateSummaryCaps(t *testing.T) {
	const script = `
print("--- FAIL: TestLong " + "a" * 100000)
for i in range(1000):
    print(f"--- FAIL: T{i}")
print("verify: FAIL v: reason")
raise SystemExit(1)
`
	// The child is python too: its lines are what a long go test failure prints.
	out, code := gateSummary(t, "gate-summary", "python3", "-I", "-c", script)
	_, summary, ok := strings.Cut(string(out), gateSummaryMark)
	if code != 1 || !ok {
		t.Fatalf("exit %d, summary %v, want 1 and a summary", code, ok)
	}
	if len(summary) >= 16<<10 {
		t.Errorf("the summary has %d bytes, want under 16 KB", len(summary))
	}
	for _, want := range []string{"verify: FAIL v: reason\n", "--- FAIL: TestLong a", "--- FAIL: T0\n", "... 951 more lines\n"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary has no %q:\n%s", want, summary)
		}
	}
	for _, line := range strings.Split(summary, "\n") {
		if len(line) > 1100 {
			t.Errorf("a line of %d characters, want at most 1100", len(line))
		}
	}

	// File and line lines that come first do not push a test's name out.
	out, _ = gateSummary(t, "gate-summary", "sh", "-c",
		`i=0; while [ $i -lt 80 ]; do echo "    x_test.go:$i: log"; i=$((i+1)); done; echo '--- FAIL: TestLast'; exit 1`)
	_, summary, _ = strings.Cut(string(out), gateSummaryMark)
	if !strings.HasPrefix(summary, "    x_test.go:0: log\n") || !strings.Contains(summary, "--- FAIL: TestLast\n... 31 more lines\n") {
		t.Errorf("want the first file lines, then TestLast, then the count:\n%s", summary)
	}

	// Nor do the lines of Python's tracebacks push out a later test's name or the total.
	out, _ = gateSummary(t, "gate-summary", "sh", "-c",
		`i=0; while [ $i -lt 20 ]; do echo "FAIL: test_$i"; echo '  File "t.py", line 1'; echo 'AssertionError: no'; i=$((i+1)); done; echo 'FAILED (failures=20)'; exit 1`)
	_, summary, _ = strings.Cut(string(out), gateSummaryMark)
	for _, want := range []string{"FAIL: test_0\n", "FAIL: test_19\n", "FAILED (failures=20)\n"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary has no %q:\n%s", want, summary)
		}
	}
}

func TestVerifyQuietPrintsOnlyFailures(t *testing.T) {
	const code = `
import runpy, sys
main = runpy.run_path("verify")["main"]
v = main.__globals__
mode = sys.argv[1]
def scenario(name):
    def run(world):
        v["say"](f"marker-{name}")
        if name == "a":
            v["note"]("note-a skipped")
        if name == "b" and mode == "fail":
            raise v["Failure"]("step", "1", "2")
        if name == "b" and mode == "error":
            raise ValueError("odd")
        if name == "b" and mode == "interrupt":
            raise KeyboardInterrupt
    return run
v["SCENARIOS"].clear()
v["SCENARIOS"].update({name: scenario(name) for name in "abc"})
sys.exit(main(["--binary", "verify", *sys.argv[2:]]))
`
	quietFail := []string{"marker-a", "marker-c", "[c] passed"}
	for _, c := range []struct {
		name, mode  string
		flags       []string
		code        int
		want, never []string
	}{
		{"all pass", "pass", nil, 0, []string{"[a] passed", "[c] passed", "note-a skipped"}, []string{"marker-"}},
		{"failure", "fail", nil, 1, []string{"marker-b\nverify: FAIL b: step: expected 1, got 2"}, quietFail},
		{"exception", "error", nil, 1, []string{"marker-b\nverify: FAIL b: unexpected error: ValueError: odd"}, quietFail},
		{"interrupt", "interrupt", nil, 1, []string{"marker-b\nverify: FAIL b: interrupted"}, quietFail},
		{"--scenario", "pass", []string{"--scenario", "a"}, 0, []string{"marker-a", "[a] passed"}, nil},
		{"--verbose", "pass", []string{"--verbose"}, 0, []string{"marker-a", "marker-b", "marker-c"}, nil},
		{"--shard", "pass", []string{"--shard", "1/2"}, 0, []string{"[a] passed", "[c] passed"}, []string{"marker-", "[b]"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("python3", append([]string{"-c", code, c.mode}, c.flags...)...)
			cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatalf("python3: %v", err)
			}
			if got := cmd.ProcessState.ExitCode(); got != c.code {
				t.Errorf("exit %d, want %d", got, c.code)
			}
			for _, want := range c.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("no %q in the output", want)
				}
			}
			for _, never := range c.never {
				if strings.Contains(string(out), never) {
					t.Errorf("%q in the output", never)
				}
			}
			if t.Failed() {
				t.Logf("output:\n%s", out)
			}
		})
	}
}

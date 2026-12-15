package scripts

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The targets take minutes, so go test ./... leaves them out. One per call:
// go test -count=1 -v -timeout 20m ./scripts -run 'TestMakeTargets/rules' -args -make
// quick has no subtest: it runs what test, rules and verify run.
var makeTargets = flag.Bool("make", false, "run the tests that run the Makefile's targets")

// makeCommand runs make at the repo root as a person would: these tests run inside
// "make rules", whose flags the inner make must not get.
func makeCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("make", args...)
	cmd.Dir = ".."
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return name == "MAKEFLAGS" || name == "MFLAGS" || name == "MAKELEVEL"
	})
	return cmd
}

// dryRun returns what "make -n" prints for the arguments.
func dryRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := makeCommand(append([]string{"-n"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("make -n %q: %v\n%s", args, err, out)
	}
	return string(out)
}

// uncovered says which rule tests no "go test" line of commands runs. dirs holds the
// directory of each test, from the repo root.
func uncovered(rows []ruleRow, dirs map[string]string, commands string) []string {
	var names []string
	for _, row := range rows {
		names = append(names, row.tests...)
	}
	if len(names) == 0 {
		return []string{"no rule names a test"}
	}
	var errs []string
	var tests [][]string
	for _, line := range strings.Split(commands, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "go" || fields[1] != "test" {
			continue
		}
		if slices.ContainsFunc(fields, func(f string) bool { return strings.HasPrefix(f, "-skip") }) {
			errs = append(errs, fmt.Sprintf("%q skips tests", line))
		}
		tests = append(tests, fields[2:])
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		runs := slices.ContainsFunc(tests, func(args []string) bool {
			listed, matches := false, true
			for i, arg := range args {
				switch {
				case arg == "-run" && i+1 < len(args), strings.HasPrefix(arg, "-run="):
					value, joined := strings.CutPrefix(arg, "-run=")
					if !joined {
						value = args[i+1]
					}
					re, err := regexp.Compile(strings.Trim(value, `'"`))
					matches = err == nil && re.MatchString(name)
				case strings.HasPrefix(arg, "./"):
					listed = listed || path.Clean(arg) == dirs[name]
				}
			}
			return listed && matches
		})
		if !runs {
			errs = append(errs, fmt.Sprintf("no go test line runs %s (package %q)", name, dirs[name]))
		}
	}
	return errs
}

func TestMakeRulesRunsEveryRuleTest(t *testing.T) {
	out := dryRun(t, "rules")
	for _, e := range uncovered(ruleRows(readRepoFile(t, "AGENTS.md")), testFuncs(t, ".."), out) {
		t.Errorf("make rules: %s", e)
	}
}

func TestRuleCoverageCheck(t *testing.T) {
	rows := func(names ...string) []ruleRow {
		var out []ruleRow
		for _, name := range names {
			out = append(out, ruleRow{"r", []string{name}})
		}
		return out
	}
	dirs := map[string]string{"TestA": "pkg", "TestAB": "pkg", "TestB": "other"}
	cases := []struct {
		name     string
		rows     []ruleRow
		commands string
		want     []string // a part of each message, in order
	}{
		{"no go test line", rows("TestA", "TestB"), "make[1]: nothing\n", []string{"TestA", "TestB"}},
		{"no rule names", rows(), "go test ./pkg\n", []string{"no rule names"}},
		{"rows that name no test", []ruleRow{{"r", nil}}, "go test ./pkg\n", []string{"no rule names"}},
		{"package without -run", rows("TestA"), "go test -race ./pkg\n", nil},
		{"-run that matches", rows("TestA"), "go test -run '^(TestA|TestB)$' ./pkg\n", nil},
		{"-run that does not match", rows("TestA"), "go test -run '^(TestB)$' ./pkg\n", []string{"TestA"}},
		{"-run matches another package", rows("TestA"), "go test -run TestA ./other\n", []string{"TestA"}},
		{"-run= that matches", rows("TestA"), "go test -run='^(TestA)$' ./pkg\n", nil},
		{"-run= that does not match", rows("TestA"), "go test -run='^(TestB)$' ./pkg\n", []string{"TestA"}},
		{"prefix of an anchored name", rows("TestA"), "go test -run '^(TestAB)$' ./pkg\n", []string{"TestA"}},
		{"-skip", rows("TestA"), "go test -skip TestB ./pkg\n", []string{"skips"}},
		{"same name in two rows, covered", rows("TestA", "TestA"), "go test ./pkg\n", nil},
		{"same name in two rows, not covered", rows("TestA", "TestA"), "go test ./other\n", []string{"TestA"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := uncovered(c.rows, dirs, c.commands)
			if !slices.EqualFunc(got, c.want, strings.Contains) {
				t.Errorf("messages %q, want %q", got, c.want)
			}
		})
	}
}

func TestMakeAllRunsTheWholeGate(t *testing.T) {
	all := dryRun(t, "all")
	for _, want := range []string{
		"gofmt -l",
		"GOOS=linux go vet ./...",
		"GOOS=darwin go vet ./...",
		"go test -race",
		"test_runner.py",
		"scripts/verify",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("make -n all does not run %q:\n%s", want, all)
		}
	}
	// The strings above also come from "test" and "verify": only the rule tests show
	// that "all" runs "rules".
	for _, e := range uncovered(ruleRows(readRepoFile(t, "AGENTS.md")), testFuncs(t, ".."), all) {
		t.Errorf("make all: %s", e)
	}
	if plain := dryRun(t); plain != all {
		t.Errorf("make -n:\n%s\nwant what make -n all prints:\n%s", plain, all)
	}
}

func TestMakeChangedRunsTheProgram(t *testing.T) {
	got := recipeLines(dryRun(t, "changed"))
	if want := [][]string{{"go", "run", "./scripts/changed"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("make -n changed runs %q, want %q", got, want)
	}
}

// recipeLines returns the fields of each command in what "make -n" printed, without
// make's own recursion and directory lines.
func recipeLines(out string) [][]string {
	var lines [][]string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(path.Base(fields[0]), "make") {
			continue
		}
		lines = append(lines, fields)
	}
	return lines
}

// The board runs make quick and CI runs make all: -race everywhere, and -count=1 on the
// cached product packages, are all that may differ.
func TestQuickDiffersFromAllOnlyInRaceAndCount(t *testing.T) {
	want := recipeLines(dryRun(t, "all"))
	cached := 0
	for i, fields := range want {
		isCached := slices.Contains(fields, "$pkgs")
		if isCached {
			cached++
			// The loop below would hide their absence: CI must not use cached results.
			if !slices.Contains(fields, "-race") || !slices.Contains(fields, "-count=1") {
				t.Errorf("make -n all runs %q, want -race and -count=1", fields)
			}
		}
		want[i] = slices.DeleteFunc(fields, func(f string) bool {
			return f == "-race" || f == "-count=1" && isCached
		})
	}
	if cached != 1 {
		t.Fatalf("make -n all has %d lines with $pkgs, want 1", cached)
	}
	got := recipeLines(dryRun(t, "quick"))
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("make -n quick runs:\n%q\nwant:\n%q", got, want)
	}
}

// make quick hands its sub-make a TMPDIR in memory, and none when told not to.
func TestQuickPutsTempDirsInMemory(t *testing.T) {
	if quick := dryRun(t, "quick"); !strings.Contains(quick, `quick-tmpdir "/dev/shm"`) {
		t.Errorf("make -n quick asks for no TMPDIR in memory:\n%s", quick)
	}
	if off := dryRun(t, "quick", "QUICK_TMPDIR="); strings.Contains(off, "/dev/shm") {
		t.Errorf("make -n quick QUICK_TMPDIR= still uses /dev/shm:\n%s", off)
	}
}

// The temp dirs stay on disk when the directory is missing or too small for go test.
func TestQuickTmpdirNeedsRoom(t *testing.T) {
	dir := t.TempDir()
	for want, args := range map[string][]string{
		"TMPDIR=" + dir + "\n": {dir, "1"},
		"":                     {dir, "999999999999"},
	} {
		out, err := exec.Command("sh", append([]string{"quick-tmpdir"}, args...)...).CombinedOutput()
		if err != nil || string(out) != want {
			t.Errorf("quick-tmpdir %q = %q, %v; want %q", args, out, err, want)
		}
	}
	if out, err := exec.Command("sh", "quick-tmpdir", dir+"/absent").CombinedOutput(); err != nil || len(out) != 0 {
		t.Errorf("quick-tmpdir on no directory = %q, %v; want nothing", out, err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("quick-tmpdir left %v in the directory, %v", left, err)
	}
}

func TestQuickKeepsUncachedPackages(t *testing.T) {
	quick := dryRun(t, "quick")
	uncached := slices.ContainsFunc(recipeLines(quick), func(fields []string) bool {
		return fields[0] == "go" && slices.Contains(fields, "-count=1") &&
			slices.Contains(fields, "./kit/runner") && slices.Contains(fields, "./internal/store/aimemory")
	})
	if !uncached {
		t.Errorf("make -n quick has no go test -count=1 line for ./kit/runner and ./internal/store/aimemory:\n%s", quick)
	}
	for _, e := range uncovered(ruleRows(readRepoFile(t, "AGENTS.md")), testFuncs(t, ".."), quick) {
		t.Errorf("make quick: %s", e)
	}
}

// The inner go test ./scripts has no -make, so it does not come back here.
func TestMakeTargets(t *testing.T) {
	if !*makeTargets {
		t.Skip("runs the Makefile's targets: run with -args -make")
	}
	for _, target := range []string{"test", "rules", "verify"} {
		t.Run(target, func(t *testing.T) {
			out, err := makeCommand(target).CombinedOutput()
			t.Logf("make %s:\n%s", target, out)
			if err != nil {
				t.Errorf("make %s: %v", target, err)
			}
		})
	}
}

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// Result is what running one mutant showed.
type Result struct {
	Mutant Mutant
	// Status is killed, survived, notviable, memory (the group's RSS passed
	// the cap) or interrupted (the run was stopped while this mutant ran).
	// The last three count in no kill and no survivor figure.
	Status   string
	KilledBy []string
}

// TestRow is one test's score: the mutants it fails and those only it fails.
type TestRow struct {
	Name   string
	Kills  int
	Unique int
}

// Summary is the part of the report read per test.
type Summary struct {
	PerTest    []TestRow
	Survivors  []Mutant
	ZeroUnique []string
}

type event struct {
	Action string
	Test   string
	Output string
}

// parseEvents reads a `go test -json` stream: the top-level tests that failed
// and that passed, and whether the package failed to build.
func parseEvents(r io.Reader) (failed, passed []string, buildFailed bool) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	pkgFailed, compilerText := false, false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			compilerText = true // plain text between events is the compiler's
			continue
		}
		top, _, _ := strings.Cut(e.Test, "/")
		switch {
		case e.Action == "build-fail":
			buildFailed = true
		case e.Action == "build-output":
			compilerText = true
		case e.Action == "fail" && e.Test == "":
			pkgFailed = true
		case e.Action == "fail":
			failed = append(failed, top)
		case e.Action == "pass" && e.Test != "" && e.Test == top:
			passed = append(passed, top)
		case e.Action == "output" && (strings.Contains(e.Output, "[build failed]") || strings.Contains(e.Output, "[setup failed]")):
			compilerText = true
		}
	}
	failed, passed = dedupe(failed), dedupe(passed)
	if pkgFailed && len(failed) == 0 && compilerText {
		buildFailed = true
	}
	return failed, passed, buildFailed
}

func dedupe(s []string) []string {
	sort.Strings(s)
	return slices.Compact(s)
}

// parseTestJSON returns the sorted top-level names of the failing tests.
func parseTestJSON(r io.Reader) (failed []string, buildFailed bool) {
	failed, _, buildFailed = parseEvents(r)
	return failed, buildFailed
}

// summarize counts kills per test. A not viable, memory or interrupted mutant counts nowhere.
func summarize(results []Result, allTests []string) Summary {
	rows := map[string]*TestRow{}
	row := func(n string) *TestRow {
		if rows[n] == nil {
			rows[n] = &TestRow{Name: n}
		}
		return rows[n]
	}
	for _, n := range allTests {
		row(n)
	}
	var s Summary
	for _, r := range results {
		switch r.Status {
		case "survived":
			s.Survivors = append(s.Survivors, r.Mutant)
		case "killed":
			for _, n := range r.KilledBy {
				row(n).Kills++
			}
			if len(r.KilledBy) == 1 {
				row(r.KilledBy[0]).Unique++
			}
		}
	}
	for _, t := range rows {
		s.PerTest = append(s.PerTest, *t)
	}
	sort.Slice(s.PerTest, func(i, j int) bool {
		a, b := s.PerTest[i], s.PerTest[j]
		if a.Unique != b.Unique {
			return a.Unique > b.Unique
		}
		if a.Kills != b.Kills {
			return a.Kills > b.Kills
		}
		return a.Name < b.Name
	})
	for _, n := range dedupe(slices.Clone(allTests)) {
		if rows[n].Unique == 0 {
			s.ZeroUnique = append(s.ZeroUnique, n)
		}
	}
	return s
}

func writeHeader(w io.Writer) {
	fmt.Fprintln(w, "id\tfile:line\toperator\tstatus\tkilled_by")
}

func writeRow(w io.Writer, r Result) {
	m := r.Mutant
	fmt.Fprintf(w, "%d\t%s:%d\t%s\t%s\t%s\n", m.ID, m.File, m.Line, m.Operator, r.Status, strings.Join(r.KilledBy, ","))
}

// writeReport is the whole report in one call: header, rows, summary.
func writeReport(w io.Writer, results []Result, s Summary) {
	writeHeader(w)
	for _, r := range results {
		writeRow(w, r)
	}
	writeSummary(w, results, s)
}

func writeSummary(w io.Writer, results []Result, s Summary) {
	fmt.Fprintln(w, "\n# per test")
	for _, t := range s.PerTest {
		fmt.Fprintf(w, "%s\t%d\t%d\n", t.Name, t.Kills, t.Unique)
	}
	fmt.Fprintln(w, "\n# survivors")
	for _, m := range s.Survivors {
		fmt.Fprintf(w, "%s:%d\t%s\n", m.File, m.Line, m.Operator)
	}
	fmt.Fprintln(w, "\n# zero unique kills")
	for _, n := range s.ZeroUnique {
		fmt.Fprintln(w, n)
	}
}

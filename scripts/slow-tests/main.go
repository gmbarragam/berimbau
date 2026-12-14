// Command slow-tests runs each package's tests a few times, one package at a time, and prints
// the wall time of every run and the slowest top-level tests by median elapsed time.
//
// usage: go run ./scripts/slow-tests [--count N] [--top N] <package>...
//
//	--count N  runs of each package (default 3)
//	--top N    tests printed per package (default 20)
//
// Each run is "go test -json -count=1 -trimpath". Subtests are not listed: their time is in
// their parent's. Exit 1: a run failed (the failing tests or the output are named). Exit 2:
// usage error.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const usage = "usage: go run ./scripts/slow-tests [--count N] [--top N] <package>..."

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type timing struct {
	pkg, test string
	elapsed   []float64
}

func (t timing) median() float64 {
	s := slices.Clone(t.elapsed)
	slices.Sort(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	return (s[(n-1)/2] + s[n/2]) / 2
}

type event struct {
	Action, Package, Test, Output string
	Elapsed                       float64
}

// read adds one run's top-level pass and fail times to into and returns the names of what
// failed, and the output lines of the run for when no test is named.
func read(r io.Reader, pkg string, into map[string]*timing) (failed []string, output string) {
	var out strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			out.Write(sc.Bytes())
			out.WriteByte('\n')
			continue
		}
		out.WriteString(e.Output)
		if (e.Action != "pass" && e.Action != "fail") || e.Test == "" || strings.Contains(e.Test, "/") {
			continue
		}
		if e.Action == "fail" {
			failed = append(failed, e.Test)
		}
		if into[e.Test] == nil {
			into[e.Test] = &timing{pkg: pkg, test: e.Test}
		}
		into[e.Test].elapsed = append(into[e.Test].elapsed, e.Elapsed)
	}
	return failed, out.String()
}

// slowest is the top timings by median, longest first; ties sort by name.
func slowest(all map[string]*timing, top int) []timing {
	out := make([]timing, 0, len(all))
	for _, t := range all {
		out = append(out, *t)
	}
	slices.SortFunc(out, func(a, b timing) int {
		if c := cmp.Compare(b.median(), a.median()); c != 0 {
			return c
		}
		return strings.Compare(a.test, b.test)
	})
	return out[:min(top, len(out))]
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("slow-tests", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	count := fs.Int("count", 3, "")
	top := fs.Int("top", 20, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "slow-tests: %v\n%s\n", err, usage)
		return 2
	}
	if *count < 1 || *top < 1 || fs.NArg() == 0 {
		fmt.Fprintf(stderr, "slow-tests: --count and --top must be 1 or more, with at least one package\n%s\n", usage)
		return 2
	}
	for _, pkg := range fs.Args() {
		all := map[string]*timing{}
		var walls []string
		for range *count {
			cmd := exec.Command("go", "test", "-json", "-count=1", "-trimpath", pkg)
			var buf bytes.Buffer
			cmd.Stdout, cmd.Stderr = &buf, &buf
			start := time.Now()
			err := cmd.Run()
			walls = append(walls, fmt.Sprintf("%.1fs", time.Since(start).Seconds()))
			failed, output := read(&buf, pkg, all)
			if err != nil {
				if len(failed) > 0 {
					fmt.Fprintf(stderr, "slow-tests: %s: failing tests: %s\n", pkg, strings.Join(failed, " "))
				} else {
					fmt.Fprintf(stderr, "slow-tests: %s: %v\n%s", pkg, err, output)
				}
				return 1
			}
		}
		fmt.Fprintf(stdout, "%s: wall %s\n", pkg, strings.Join(walls, " "))
		for _, t := range slowest(all, *top) {
			runs := make([]string, len(t.elapsed))
			for i, e := range t.elapsed {
				runs[i] = fmt.Sprintf("%.2f", e)
			}
			fmt.Fprintf(stdout, "  %7.2fs  %s  (%s)\n", t.median(), t.test, strings.Join(runs, " "))
		}
	}
	return 0
}

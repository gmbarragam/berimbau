// Command test-value measures which tests earn their place: it applies a fixed
// set of AST mutants, one at a time, to the non-test files of one package and
// records which tests fail for each. It never writes the checkout.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/build"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const helpText = `usage: test-value [--sample N] [--seed S] [--timeout D] [--out FILE] <package>

Measures what each test of one package protects. It mutates the package's
non-test Go files (operators: eq-flip, cmp-flip, logic-flip, bool-lit,
drop-err-return, zero-return), runs the package's tests once per mutant, and
prints a TSV (id, file:line, operator, status, killed_by) followed by the
sections "# per test" (kills and unique kills), "# survivors" and
"# zero unique kills".

A test earns its place by a unique kill (a mutant only it fails) or by guarding
a named past bug. A test with no unique kill is a trim candidate; a surviving
mutant is a gap. The tool only measures: it deletes no test.

Each mutant is run with "go test -overlay", which maps the checkout's file to a
temporary copy. This is the one deviation from copying the package directory:
the checkout is never written and module imports keep working. One go test runs
at a time, in its own process group; a mutant that outlives --timeout is killed
by that group's pid and counts as killed by no test.

Flags:
  --sample N     run N random mutants (default: all; 0 runs none)
  --seed S       seed of --sample (default 1)
  --timeout D    limit per mutant (default 2m)
  --out FILE     write the report to FILE (default stdout)

A full run goes beside live boards, so run it niced and with few cores:

  nice -n 19 env GOMAXPROCS=2 go run ./scripts/test-value --sample 30 ./internal/board
`

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test-value", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sampleN := fs.Int("sample", -1, "")
	seed := fs.Int64("seed", 1, "")
	timeout := fs.Duration("timeout", 2*time.Minute, "")
	out := fs.String("out", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, helpText)
			return 0
		}
		fmt.Fprintf(stderr, "test-value: %v\n\n%s", err, helpText)
		return 2
	}
	sampled := false
	fs.Visit(func(f *flag.Flag) { sampled = sampled || f.Name == "sample" })
	switch {
	case fs.NArg() != 1:
		fmt.Fprintf(stderr, "test-value: want one package path, got %d\n\n%s", fs.NArg(), helpText)
		return 2
	case sampled && *sampleN < 0:
		fmt.Fprintf(stderr, "test-value: --sample must be 0 or more\n\n%s", helpText)
		return 2
	case *timeout <= 0:
		fmt.Fprintf(stderr, "test-value: --timeout must be positive\n\n%s", helpText)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	r, err := newRunner(fs.Arg(0), *timeout)
	if err != nil {
		fmt.Fprintf(stderr, "test-value: %v\n", err)
		return 1
	}
	defer r.close()

	all, failed, err := r.baseline(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "test-value: %v\n", err)
		return 1
	}
	if len(failed) > 0 || all == nil {
		fmt.Fprintf(stderr, "test-value: the baseline is red; failing tests: %s\n", strings.Join(failed, " "))
		return 1
	}

	ms := r.mutants
	if sampled {
		ms = sample(ms, *sampleN, *seed)
	}
	results := make([]Result, 0, len(ms))
	for _, m := range ms {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "test-value: interrupted")
			return 1
		}
		results = append(results, r.runMutant(ctx, m))
	}
	w := stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(stderr, "test-value: %v\n", err)
			return 1
		}
		defer f.Close()
		w = f
	}
	writeReport(w, results, summarize(results, all))
	return 0
}

// startedPID, when set, is told the pid of every go test the tool starts.
var startedPID func(pid int)

type runner struct {
	pkg     string
	timeout time.Duration
	tmp     string
	sources map[string][]byte // display name -> original bytes
	abs     map[string]string // display name -> absolute path in the checkout
	mutants []Mutant
}

func newRunner(pkg string, timeout time.Duration) (*runner, error) {
	dir, err := filepath.Abs(pkg)
	if err != nil {
		return nil, err
	}
	bp, err := build.ImportDir(dir, 0)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "test-value-")
	if err != nil {
		return nil, err
	}
	r := &runner{pkg: pkg, timeout: timeout, tmp: tmp, sources: map[string][]byte{}, abs: map[string]string{}}
	for _, name := range bp.GoFiles {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		if err != nil {
			r.close()
			return nil, err
		}
		display := filepath.ToSlash(filepath.Join(filepath.Clean(pkg), name))
		r.sources[display], r.abs[display] = src, path
		r.mutants = append(r.mutants, mutants(src, display)...)
	}
	for i := range r.mutants {
		r.mutants[i].ID = i + 1
	}
	return r, nil
}

func (r *runner) close() { os.RemoveAll(r.tmp) }

// goTest runs go test on the package, optionally through an overlay, and
// returns the event stream. A timeout kills the process group by its pid.
func (r *runner) goTest(ctx context.Context, overlay string, limit time.Duration) (out []byte, timedOut bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args := []string{"test", "-json", "-count=1", "-failfast=false"}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, r.pkg)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	if startedPID != nil {
		startedPID(cmd.Process.Pid)
	}
	err = cmd.Wait()
	return buf.Bytes(), ctx.Err() == context.DeadlineExceeded, err
}

// baseline runs the unmutated package: its passing top-level tests, or its
// failing ones.
func (r *runner) baseline(ctx context.Context) (all, failed []string, err error) {
	out, timedOut, runErr := r.goTest(ctx, "", 10*time.Minute)
	if timedOut {
		return nil, nil, errors.New("the baseline timed out")
	}
	failed, passed, built := parseEvents(bytes.NewReader(out))
	if built {
		return nil, nil, fmt.Errorf("the baseline does not build:\n%s", out)
	}
	if runErr != nil && len(failed) == 0 {
		return nil, nil, fmt.Errorf("the baseline failed: %v\n%s", runErr, out)
	}
	return passed, failed, nil
}

func (r *runner) runMutant(ctx context.Context, m Mutant) Result {
	res := Result{Mutant: m, Status: "notviable"}
	mutated := filepath.Join(r.tmp, "mutated.go")
	overlay := filepath.Join(r.tmp, "overlay.json")
	if err := os.WriteFile(mutated, m.apply(r.sources[m.File]), 0o600); err != nil {
		return res
	}
	js, _ := json.Marshal(map[string]map[string]string{"Replace": {r.abs[m.File]: mutated}})
	if err := os.WriteFile(overlay, js, 0o600); err != nil {
		return res
	}
	out, timedOut, err := r.goTest(ctx, overlay, r.timeout)
	if timedOut {
		res.Status = "killed"
		return res
	}
	failed, buildFailed := parseTestJSON(bytes.NewReader(out))
	switch {
	case buildFailed:
	case len(failed) > 0:
		res.Status, res.KilledBy = "killed", failed
	case err != nil:
		res.Status = "killed" // the test binary died without naming a test
	default:
		res.Status = "survived"
	}
	return res
}

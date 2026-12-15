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
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

const helpText = `usage: test-value [--sample N] [--seed S] [--run RE] [--skip RE] [--ids LIST] [--timeout D] [--max-mem SIZE] [--out FILE] <package>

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
the checkout is never written and module imports keep working. The overlay is
also added to the run's GOFLAGS, so a binary a test builds holds the mutant too.
One go test runs
at a time, in its own process group, which is the bound on total children; a
mutant that outlives --timeout is killed by that group's pid and counts as
killed by no test. After the kill the tool waits up to 5 s for the group to be
gone before it reports the mutant done.

Each run also has a memory cap: every 50 ms the tool sums the resident memory
of the group (reading /proc, Linux only) and kills the group when the sum passes
--max-mem. That mutant gets status "memory" and no killed_by, and counts as
neither a kill nor a survivor; the run goes on. Elsewhere there is no cap.

The TSV rows are written as each mutant finishes; the sections only at the end.
On SIGINT or SIGTERM the finished rows stay, the running mutant gets one row
with status "interrupted", there is no summary, and the exit status is 1.

Flags:
  --sample N     run N random mutants (default: all; 0 runs none)
  --seed S       seed of --sample (default 1)
  --run RE       run only the tests go test -run RE selects, baseline included
  --skip RE      leave out the tests go test -skip RE selects, baseline included
  --ids LIST     run only these mutants, as comma-separated ids of the report;
                 an id the package does not have is a usage error. Ids hold while
                 the package's non-test files are unchanged
  --timeout D    limit per mutant (default 2m)
  --max-mem SIZE memory cap of each mutant's run: bytes or a K, M, G, KiB, MiB,
                 GiB suffix (default 1GiB)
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
	maxMemFlag := fs.String("max-mem", "1GiB", "")
	runRE := fs.String("run", "", "")
	skipRE := fs.String("skip", "", "")
	idList := fs.String("ids", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, helpText)
			return 0
		}
		fmt.Fprintf(stderr, "test-value: %v\n\n%s", err, helpText)
		return 2
	}
	sampled, chosen := false, false
	fs.Visit(func(f *flag.Flag) {
		sampled = sampled || f.Name == "sample"
		chosen = chosen || f.Name == "ids"
	})
	var ids []int
	if chosen {
		for _, s := range strings.Split(*idList, ",") {
			id, err := strconv.Atoi(s)
			if err != nil {
				fmt.Fprintf(stderr, "test-value: --ids: %q is not a mutant id\n\n%s", s, helpText)
				return 2
			}
			ids = append(ids, id)
		}
		slices.Sort(ids)
		ids = slices.Compact(ids)
	}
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
	maxMem, err := parseSize(*maxMemFlag)
	if err != nil {
		fmt.Fprintf(stderr, "test-value: --max-mem: %v\n\n%s", err, helpText)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	r, err := newRunner(fs.Arg(0), *timeout, maxMem)
	if err != nil {
		fmt.Fprintf(stderr, "test-value: %v\n", err)
		return 1
	}
	defer r.close()

	r.run, r.skip = *runRE, *skipRE

	ms := r.mutants
	if chosen {
		ms = nil
		for _, id := range ids {
			if id < 1 || id > len(r.mutants) {
				fmt.Fprintf(stderr, "test-value: --ids: no mutant %d, the package has %d\n\n%s", id, len(r.mutants), helpText)
				return 2
			}
			ms = append(ms, r.mutants[id-1])
		}
	}

	all, failed, err := r.baseline(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "test-value: %v\n", err)
		return 1
	}
	if len(failed) == 0 && all == nil && (r.run != "" || r.skip != "") {
		fmt.Fprintf(stderr, "test-value: no test ran: check --run %q and --skip %q\n", r.run, r.skip)
		return 1
	}
	if len(failed) > 0 || all == nil {
		fmt.Fprintf(stderr, "test-value: the baseline is red; failing tests: %s\n", strings.Join(failed, " "))
		return 1
	}

	if sampled {
		ms = sample(ms, *sampleN, *seed)
	}
	w := stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintf(stderr, "test-value: %v\n", err)
			return 1
		}
		defer f.Close()
		w = f // an unbuffered file: every row reaches it as it is written
	}
	if !memCapSupported {
		fmt.Fprintln(stderr, "test-value: no memory cap on this platform")
	}
	writeHeader(w)
	results := make([]Result, 0, len(ms))
	for _, m := range ms {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "test-value: interrupted")
			return 1
		}
		res := r.runMutant(ctx, m)
		writeRow(w, res)
		if res.Status == "interrupted" {
			fmt.Fprintln(stderr, "test-value: interrupted")
			return 1
		}
		if res.Status == "leaked" {
			fmt.Fprintln(stderr, "test-value: stopped: a mutant's tests wrote into the checkout; remove what it wrote and fix the test's isolation")
			return 3
		}
		results = append(results, res)
	}
	writeSummary(w, results, summarize(results, all))
	return 0
}

// startedPID, when set, is told the pid of every go test the tool starts.
var startedPID func(pid int)

type runner struct {
	pkg     string
	dir     string   // the package directory, watched for files a run leaves
	goEnv   []string // go caches pinned for sandboxEnv
	timeout time.Duration
	maxMem  int64
	run     string // go test -run and -skip, empty for none
	skip    string
	tmp     string
	sources map[string][]byte // display name -> original bytes
	abs     map[string]string // display name -> absolute path in the checkout
	mutants []Mutant
}

func newRunner(pkg string, timeout time.Duration, maxMem int64) (*runner, error) {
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
	goEnv, err := goCaches()
	if err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	r := &runner{pkg: pkg, dir: dir, goEnv: goEnv, timeout: timeout, maxMem: maxMem, tmp: tmp, sources: map[string][]byte{}, abs: map[string]string{}}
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
func (r *runner) goTest(ctx context.Context, overlay string, limit time.Duration) (out []byte, timedOut, overMem bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args := []string{"test", "-json", "-count=1", "-failfast=false"}
	if overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	if r.run != "" {
		args = append(args, "-run", r.run)
	}
	if r.skip != "" {
		args = append(args, "-skip", r.skip)
	}
	home, err := os.MkdirTemp(r.tmp, "home-")
	if err != nil {
		return nil, false, false, err
	}
	defer os.RemoveAll(home)
	before, err := listFiles(r.dir)
	if err != nil {
		return nil, false, false, err
	}
	cmd := exec.CommandContext(ctx, "go", append(args, r.pkg)...)
	cmd.Env = sandboxEnv(os.Environ(), home, r.goEnv)
	if overlay != "" {
		// A test that runs "go build" gets the mutant only through GOFLAGS.
		if cmd.Env, err = withOverlay(cmd.Env, overlay); err != nil {
			return nil, false, false, err
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Start(); err != nil {
		return nil, false, false, err
	}
	if startedPID != nil {
		startedPID(cmd.Process.Pid)
	}
	var over atomic.Bool
	done := make(chan struct{})
	watched := make(chan struct{})
	if memCapSupported {
		go func() {
			defer close(watched)
			r.watchMemory(cmd.Process.Pid, &over, done)
		}()
	} else {
		close(watched)
	}
	err = cmd.Wait()
	close(done)
	<-watched
	// A group sent SIGKILL can outlive Wait for a moment; a mutant reported
	// done while its processes run would load the next one.
	if !waitGroupGone(cmd.Process.Pid, groupGoneWithin) {
		fmt.Fprintf(os.Stderr, "test-value: process group %d is still there after %s\n", cmd.Process.Pid, groupGoneWithin)
	}
	if leaked := newFiles(before, r.dir); len(leaked) > 0 {
		return nil, false, false, fmt.Errorf("%w: %s", errLeak, strings.Join(leaked, ", "))
	}
	return buf.Bytes(), ctx.Err() == context.DeadlineExceeded && !over.Load(), over.Load(), err
}

// errLeak stops a run: a mutant wrote into the checkout, so its tests reach past
// their temp dirs and the next mutant could write anywhere the package can.
var errLeak = errors.New("a test run wrote files into the package directory")

// sandboxEnv is env with HOME and the XDG dirs moved under home, so a mutant
// that defeats a test's isolation writes there and not in the person's real
// config, state or user units (seen 2026-12-09: a systemd mutant rewrote the real
// ~/.config/systemd/user/berimbau.service). The go caches stay where go env put
// them, so builds stay warm.
func sandboxEnv(env []string, home string, goEnv []string) []string {
	out := make([]string, 0, len(env)+8)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "HOME" || strings.HasPrefix(k, "XDG_") || k == "GOCACHE" || k == "GOMODCACHE" || k == "GOPATH" {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"))
	return append(out, goEnv...)
}

// withOverlay adds -overlay to the GOFLAGS of env, after any flags already there.
// GOFLAGS splits on white space and takes a whole flag in quotes, with no
// escapes, so a path with white space is quoted with the quote it does not hold.
func withOverlay(env []string, overlay string) ([]string, error) {
	flag := "-overlay=" + overlay
	if strings.ContainsAny(flag, " \t\r\n") {
		switch {
		case !strings.Contains(flag, "'"):
			flag = "'" + flag + "'"
		case !strings.Contains(flag, `"`):
			flag = `"` + flag + `"`
		default:
			return nil, fmt.Errorf("%q cannot be written in GOFLAGS; set TMPDIR to a plain path", overlay)
		}
	}
	out := make([]string, 0, len(env)+1)
	flags := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GOFLAGS="); ok {
			flags = v
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOFLAGS="+strings.TrimSpace(flags+" "+flag)), nil
}

// goCaches is GOCACHE, GOMODCACHE and GOPATH as go env resolves them now, as
// KEY=value lines for sandboxEnv.
func goCaches() ([]string, error) {
	out, err := exec.Command("go", "env", "GOCACHE", "GOMODCACHE", "GOPATH").Output()
	if err != nil {
		return nil, fmt.Errorf("go env: %w", err)
	}
	vals := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(vals) != 3 {
		return nil, fmt.Errorf("go env: %q", out)
	}
	return []string{"GOCACHE=" + vals[0], "GOMODCACHE=" + vals[1], "GOPATH=" + vals[2]}, nil
}

// listFiles is every path under dir.
func listFiles(dir string) (map[string]bool, error) {
	seen := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		seen[p] = true
		return nil
	})
	return seen, err
}

// newFiles is the paths under dir that were not in before.
func newFiles(before map[string]bool, dir string) []string {
	now, err := listFiles(dir)
	if err != nil {
		return []string{dir + ": " + err.Error()}
	}
	var added []string
	for p := range now {
		if !before[p] {
			added = append(added, p)
		}
	}
	return added
}

// groupGoneWithin bounds the wait for a killed group to disappear.
const groupGoneWithin = 5 * time.Second

// waitGroupGone polls until no process is left in group pgid (ESRCH) and
// reports whether that happened within the bound.
func waitGroupGone(pgid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		if syscall.Kill(-pgid, 0) == syscall.ESRCH {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pollEvery is how often the watcher sums the group's memory.
const pollEvery = 50 * time.Millisecond

// peakRSS, when set, is told every group size the watcher measures.
var peakRSS func(int64)

// watchMemory polls the group's resident memory until done closes and kills
// the whole group when the sum passes the cap.
func (r *runner) watchMemory(pgid int, over *atomic.Bool, done <-chan struct{}) {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		sum, err := groupRSS(pgid)
		if err != nil {
			continue
		}
		if peakRSS != nil {
			peakRSS(sum)
		}
		if sum > r.maxMem {
			over.Store(true)
			syscall.Kill(-pgid, syscall.SIGKILL)
			return
		}
	}
}

// parseSize reads a positive byte count: plain bytes or a K, M, G, KiB, MiB
// or GiB suffix (all powers of 1024).
func parseSize(s string) (int64, error) {
	num, mult := s, int64(1)
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}} {
		if strings.HasSuffix(s, u.suffix) {
			num, mult = strings.TrimSuffix(s, u.suffix), u.mult
			break
		}
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/mult {
		return 0, fmt.Errorf("%q is not a positive size (bytes, or K, M, G, KiB, MiB, GiB)", s)
	}
	return n * mult, nil
}

// baseline runs the unmutated package: its passing top-level tests, or its
// failing ones.
func (r *runner) baseline(ctx context.Context) (all, failed []string, err error) {
	out, timedOut, overMem, runErr := r.goTest(ctx, "", 10*time.Minute)
	if overMem {
		return nil, nil, errors.New("the baseline passed the memory cap")
	}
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
	out, timedOut, overMem, err := r.goTest(ctx, overlay, r.timeout)
	if errors.Is(err, errLeak) {
		fmt.Fprintf(os.Stderr, "test-value: mutant %d (%s %s): %v\n", m.ID, fmt.Sprintf("%s:%d", m.File, m.Line), m.Operator, err)
		res.Status = "leaked"
		return res
	}
	if overMem {
		res.Status = "memory"
		return res
	}
	if ctx.Err() != nil {
		res.Status = "interrupted"
		return res
	}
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

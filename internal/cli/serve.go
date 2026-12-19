package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"berimbau/internal/atomicfile"
	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
	"berimbau/internal/spantrace"
)

const serveUsage = "usage: berimbau serve [--interval <duration>] [--once]"

// serveTickFile is what serve leaves in a board's runs directory after each tick of it:
// the first line is ok or error: <msg>, and the file's mtime is when it last ticked.
const serveTickFile = "serve-tick"

// serveJSONFile sits next to boards.toml and says which binary the running serve is.
const serveJSONFile = "serve.json"

// serveCmd is `serve`: tick every registered board in turn, forever (or once).
func serveCmd(ctx context.Context, args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("serve", ownSpecs["serve"], args)
	switch {
	case err != nil:
	case a.json:
		err = errors.New("serve has no --json")
	default:
		err = intervalFlag(&a)
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau serve: %v\n%s\n", err, serveUsage)
		return exitInvalid
	}
	file, err := boards.DefaultPath()
	if err == nil {
		err = writeServeJSON(filepath.Join(filepath.Dir(file), serveJSONFile))
	}
	if err != nil {
		return exitCode(stderr, "serve", err)
	}
	// Each board's tick is a root span, not a child of the command: serve has no end to a trace.
	ctx, stop := signal.NotifyContext(spantrace.Detach(ctx), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The stamp is read before each pass (load starts it), so a command that wrote
	// during the pass wakes the next sleep at once.
	var seen int64
	// A new process has fetched nothing, so --once always fetches.
	fetches := &fetchClock{now: time.Now}
	stderr = lockedOf(stderr) // boards tick at the same time: their lines stay whole
	return serveLoop(ctx, a.interval, a.once,
		func() (*boards.Registry, error) { seen = machine.WakeStamp(); return boards.LoadReal(file) },
		func(ctx context.Context, b boards.Board) error {
			// The tick runs to its end through a signal; only the fetch after it stops.
			e, err := serveBoard(context.WithoutCancel(ctx), b, newRepo, stderr)
			// A tick that failed does not skip the fetch: update may be its cure.
			if e != nil {
				serveUpstream(ctx, b.Path, e, fetches, stderr)
			}
			return err
		},
		func(ctx context.Context, d time.Duration) { machine.Sleep(ctx, d, seen) }, stderr)
}

// serveInfo is serve.json.
type serveInfo struct {
	PID     int    `json:"pid"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// writeServeJSON records this process and binary, atomically.
func writeServeJSON(path string) error {
	data, err := json.Marshal(serveInfo{os.Getpid(), engine.Version, engine.Commit})
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
}

// writeAtomic writes data to path through a temp file in its directory.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return atomicfile.Write(path, data, 0o644)
}

// serveLoop is `serve`: each pass reloads the registry and starts a tick of every board
// that is not still ticking from an earlier pass, all at the same time, so one board's
// slow tick (a hung workspace hook) holds up no other. A board that fails is logged and
// skipped, never the end of the pass. A signal ends it once the ticks in flight have
// ended. With once it is one pass that waits for every tick: 0 when every board
// ticked, 1 when any failed.
func serveLoop(ctx context.Context, interval time.Duration, once bool,
	load func() (*boards.Registry, error), tickBoard func(context.Context, boards.Board) error,
	sleep func(context.Context, time.Duration), stderr io.Writer) int {
	log := lockedOf(stderr)
	var (
		inFlight sync.WaitGroup
		mu       sync.Mutex
		ticking  = map[string]bool{} // boards, by path, whose tick has not returned
		failures int                 // failed ticks, read by once after its wait
	)
	// start ticks b in a goroutine of its own, unless its last tick is still running.
	start := func(b boards.Board) {
		mu.Lock()
		defer mu.Unlock()
		if ticking[b.Path] {
			return
		}
		ticking[b.Path] = true
		inFlight.Add(1)
		go func() {
			defer inFlight.Done()
			err := tickRecovered(ctx, tickBoard, b)
			mu.Lock()
			delete(ticking, b.Path)
			if err != nil {
				failures++
			}
			mu.Unlock()
			if err != nil {
				fmt.Fprintf(log, "berimbau serve: %s: %v\n", b.Path, err)
			}
		}()
	}
	pass := func() (int, bool) {
		reg, err := load()
		failed := err != nil
		switch {
		case err != nil:
			fmt.Fprintf(log, "berimbau serve: %v\n", err)
		case len(reg.Boards) == 0:
			fmt.Fprintln(log, "berimbau serve: no boards registered (berimbau init registers one)")
		default:
			for _, b := range reg.Boards {
				if ctx.Err() != nil {
					break
				}
				start(b)
			}
			if once || ctx.Err() != nil {
				inFlight.Wait()
			}
			if ctx.Err() != nil {
				return exitOK, true
			}
		}
		mu.Lock()
		failed = failed || failures > 0
		mu.Unlock()
		if failed && once {
			return exitInvalid, true
		}
		return exitOK, once
	}
	code := runLoop(ctx, interval, pass, sleep, func() int { return exitOK })
	inFlight.Wait() // a signal during the sleep: the ticks in flight end first
	return code
}

// lockedWriter serialises the writes of the boards that tick at the same time, so the
// lines of their failures never interleave.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// lockedOf is w as a lockedWriter, w itself when it is one: every writer of one
// stream must share the one lock.
func lockedOf(w io.Writer) *lockedWriter {
	if l, ok := w.(*lockedWriter); ok {
		return l
	}
	return &lockedWriter{w: w}
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// tickRecovered ticks one board and turns a panic into that board's error, so one
// board's bug cannot stop serve ticking the others.
func tickRecovered(ctx context.Context, tickBoard func(context.Context, boards.Board) error, b boards.Board) (err error) {
	ctx, sp := spantrace.Start(ctx, spantrace.Tick)
	defer spantrace.Flush() // after the span ends
	defer sp.End()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return tickBoard(ctx, b)
}

// runLoop is the skeleton of serve and tick --watch: pass, sleep, until a pass says it is
// done (its code is the result) or a signal arrives during the sleep (onStop's is).
func runLoop(ctx context.Context, interval time.Duration, pass func() (code int, done bool),
	sleep func(context.Context, time.Duration), onStop func() int) int {
	for {
		if code, done := pass(); done {
			return code
		}
		_, sp := spantrace.Start(ctx, spantrace.Sleep)
		sleep(ctx, interval)
		sp.End()
		spantrace.Flush()
		if ctx.Err() != nil {
			return onStop()
		}
	}
}

// intervalFlag defaults --interval and rejects one under the minimum.
func intervalFlag(a *call) error {
	switch {
	case !a.intervalSet:
		a.interval = defaultInterval
	case a.interval < minInterval:
		return fmt.Errorf("--interval %s is under the minimum of %s", a.interval, minInterval)
	}
	return nil
}

// serveBoard ticks one board and leaves the result in its serve-tick file.
// The engine it returns is the one the tick ran on, nil when none opened.
func serveBoard(ctx context.Context, b boards.Board, newRepo NewRepo, stderr io.Writer) (*engine.Engine, error) {
	if !hasBoard(b.Path) {
		return nil, errors.New("missing (no .berimbau/ there)")
	}
	e, err := tickBoard(ctx, b, newRepo, stderr)
	line := "ok\n"
	if err != nil {
		line = "error: " + strings.ReplaceAll(err.Error(), "\n", "; ") + "\n"
	}
	// The file is the status command's record; failing to write it is not a failed tick.
	if werr := writeAtomic(filepath.Join(b.Path, ".berimbau", "runs", serveTickFile), []byte(line)); werr != nil {
		fmt.Fprintf(stderr, "berimbau serve: %s: cannot write %s: %v\n", b.Path, serveTickFile, werr)
	}
	return e, err
}

// fetchInterval is how often serve fetches each board's upstream.
const fetchInterval = 5 * time.Minute

// fetchClock is when this process last fetched each board. now is time.Time with its
// monotonic reading, so a wall clock that steps changes nothing.
type fetchClock struct {
	now  func() time.Time
	mu   sync.Mutex // boards tick at the same time, each asking for its own path
	last map[string]time.Time
}

// due reports whether the board at path is to be fetched now, and records that it is.
func (c *fetchClock) due(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if at, ok := c.last[path]; ok && now.Sub(at) < fetchInterval {
		return false
	}
	if c.last == nil {
		c.last = map[string]time.Time{}
	}
	c.last[path] = now
	return true
}

// serveUpstream fetches the board's upstream when it is due, then tells the notifiers
// if the flow is behind. Its failures are warnings: they fail no pass.
func serveUpstream(ctx context.Context, path string, e *engine.Engine, fetches *fetchClock, stderr io.Writer) {
	if ctx.Err() != nil {
		return
	}
	warn := func(what string) {
		fmt.Fprintf(stderr, "berimbau serve: %s: warning: %s\n", path, what)
	}
	if fetches.due(path) {
		if err := e.FetchUpstream(ctx); err != nil {
			warn(fmt.Sprintf("fetch: %s", strings.ReplaceAll(err.Error(), "\n", "; ")))
		}
	}
	warnings, err := e.NotifyFlowBehind(ctx)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("notifier pass: %v", err))
	}
	for _, w := range warnings {
		warn(w)
	}
}

// tickBoard is one tick of the board at b.Path, with the config the registry gives it.
// A board that does not load, and any card that failed, is an error. It acts on that
// board's own checkout, so it keeps filling a missing identity (fill).
func tickBoard(ctx context.Context, b boards.Board, newRepo NewRepo, stderr io.Writer) (*engine.Engine, error) {
	e, boardErr, err := openBoard(b.Path, b.Config, newRepo, true)
	switch {
	case err != nil:
		return nil, err
	case boardErr != nil:
		// It does not tick, but its upstream is still fetched.
		return e, boardErr
	}
	res, err := e.Tick(ctx)
	notifyPass(ctx, stderr, "serve", e)
	if err != nil {
		return e, err
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "berimbau serve: %s: warning: %s\n", b.Path, w)
	}
	var errs []error
	for _, c := range res.Cards {
		if c.Err != nil {
			errs = append(errs, fmt.Errorf("card %s: %w", c.Card, c.Err))
		}
	}
	if len(res.Cards) > 0 {
		fmt.Fprintf(stderr, "berimbau serve: %s: ticked %d card(s)\n", b.Path, len(res.Cards))
	}
	return e, errors.Join(errs...)
}

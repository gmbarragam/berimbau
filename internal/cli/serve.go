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
	"syscall"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
)

const serveUsage = "usage: berimbau serve [--interval <duration>] [--once]"

// serveTickFile is what serve leaves in a board's runs directory after each tick of it:
// the first line is ok or error: <msg>, and the file's mtime is when it last ticked.
const serveTickFile = "serve-tick"

// serveJSONFile sits next to boards.toml and says which binary the running serve is.
const serveJSONFile = "serve.json"

// serveCmd is `serve`: tick every registered board in turn, forever (or once).
func serveCmd(args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("serve", command{max: 0, flags: "interval once"}, args)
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The stamp is read before each pass (load starts it), so a command that wrote
	// during the pass wakes the next sleep at once.
	var seen int64
	return serveLoop(ctx, a.interval, a.once,
		func() (*boards.Registry, error) { seen = machine.WakeStamp(); return boards.Load(file) },
		func(b boards.Board) error { return serveBoard(b, newRepo, stderr) },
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
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(0o644), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// serveLoop is `serve`: each pass reloads the registry and ticks every board in file
// order; a board that fails is logged and skipped, never the end of the pass. A signal
// ends it after the board in progress. With once it is one pass: 0 when every board
// ticked, 1 when any failed.
func serveLoop(ctx context.Context, interval time.Duration, once bool,
	load func() (*boards.Registry, error), tickBoard func(boards.Board) error,
	sleep func(context.Context, time.Duration), stderr io.Writer) int {
	pass := func() (int, bool) {
		reg, err := load()
		failed := err != nil
		switch {
		case err != nil:
			fmt.Fprintf(stderr, "berimbau serve: %v\n", err)
		case len(reg.Boards) == 0:
			fmt.Fprintln(stderr, "berimbau serve: no boards registered (berimbau init registers one)")
		default:
			for _, b := range reg.Boards {
				if err := tickBoard(b); err != nil {
					fmt.Fprintf(stderr, "berimbau serve: %s: %v\n", b.Path, err)
					failed = true
				}
				if ctx.Err() != nil {
					return exitOK, true
				}
			}
		}
		if failed && once {
			return exitInvalid, true
		}
		return exitOK, once
	}
	return runLoop(ctx, interval, pass, sleep, func() int { return exitOK })
}

// runLoop is the skeleton of serve and tick --watch: pass, sleep, until a pass says it is
// done (its code is the result) or a signal arrives during the sleep (onStop's is).
func runLoop(ctx context.Context, interval time.Duration, pass func() (code int, done bool),
	sleep func(context.Context, time.Duration), onStop func() int) int {
	for {
		if code, done := pass(); done {
			return code
		}
		sleep(ctx, interval)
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
func serveBoard(b boards.Board, newRepo NewRepo, stderr io.Writer) error {
	if !hasBoard(b.Path) {
		return errors.New("missing (no .berimbau/ there)")
	}
	err := tickBoard(b, newRepo, stderr)
	line := "ok\n"
	if err != nil {
		line = "error: " + strings.ReplaceAll(err.Error(), "\n", "; ") + "\n"
	}
	// The file is the status command's record; failing to write it is not a failed tick.
	if werr := writeAtomic(filepath.Join(b.Path, ".berimbau", "runs", serveTickFile), []byte(line)); werr != nil {
		fmt.Fprintf(stderr, "berimbau serve: %s: cannot write %s: %v\n", b.Path, serveTickFile, werr)
	}
	return err
}

// tickBoard is one tick of the board at b.Path, with the config the registry gives it.
// A board that does not load, and any card that failed, is an error. It acts on that
// board's own checkout, so it keeps filling a missing identity (openAt, not openOther).
func tickBoard(b boards.Board, newRepo NewRepo, stderr io.Writer) error {
	e, boardErr, err := openAt(b.Path, b.Config, newRepo)
	if err == nil {
		err = boardErr
	}
	if err != nil {
		return err
	}
	res, err := e.Tick(context.Background())
	notifyPass(stderr, "serve", e)
	if err != nil {
		return err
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
	return errors.Join(errs...)
}

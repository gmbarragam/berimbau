package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

const (
	defaultInterval = 15 * time.Second
	minInterval     = time.Second
)

// watchFlags checks the flags of `tick --watch` and sets the default interval.
func (a *call) watchFlags() error {
	switch {
	case !a.watch && (a.intervalSet || a.forever):
		return errors.New("--interval and --forever only go with --watch")
	case !a.intervalSet:
		a.interval = defaultInterval
	case a.interval < minInterval:
		return fmt.Errorf("--interval %s is under the minimum of %s", a.interval, minInterval)
	}
	return nil
}

// waitsOnEngine reports whether tick still has something to do for a card taken
// here: it is idle, running or interrupted, with no hold. Everything else needs a
// person (awaiting_human, a hold such as needs_take or no_active_flow, stopped,
// failed) or is over (done, cancelled). A card that passed its gate is idle until
// the next tick moves it, so approve keeps the watch alive.
func waitsOnEngine(v engine.View) bool {
	if v.Hold != nil {
		return false
	}
	switch v.Card.Status {
	case state.Idle, state.Running, state.Interrupted:
		return true
	}
	return false
}

// pause is the watch's sleep; a test replaces it with a fake clock.
var pause = sleep

// watch runs ticks until nothing taken here waits on the engine, or a signal; with
// --forever only a signal or a failure ends it.
func watch(a call, stdout, stderr io.Writer, newRepo NewRepo) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pass := func() (string, tickPass) {
		var out bytes.Buffer
		p := tickOnce(a.json, true, a.forever, &out, stderr, newRepo)
		if p.quiet {
			out.Reset()
		}
		return out.String(), p
	}
	poll := func() tickPass { return pollOnce(newRepo, stderr) }
	return watchLoop(ctx, a.interval, a.forever, pass, poll, pause, stdout, stderr)
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// watchLoop is `tick --watch`: pass, print what it did unless it is what the last
// pass printed, sleep. It holds no lock while it sleeps: each pass takes and drops
// the tick lock itself. A signal ends it after the pass that is running, and agents
// are not touched: they are detached.
//
// With forever, a pass that leaves nothing live makes the watch idle: it only polls,
// until the poll is live or sees a board the last pass did not.
func watchLoop(ctx context.Context, interval time.Duration, forever bool,
	pass func() (string, tickPass), poll func() tickPass, sleep func(context.Context, time.Duration),
	stdout, stderr io.Writer) int {
	last, seen, idle := "", "", false
	for {
		tick := true
		if idle {
			p := poll()
			switch {
			case p.code != exitOK:
				return p.code
			case ctx.Err() != nil:
				return stoppedBySignal(stderr)
			case p.live:
				fmt.Fprintln(stderr, "berimbau tick: resuming: a card taken here waits on the engine again")
				// What the resumed card does may read as the last thing printed did.
				idle, last = false, ""
			default:
				tick = p.seen != seen
			}
		}
		if tick {
			out, p := pass()
			if out != "" && out != last {
				io.WriteString(stdout, out)
			}
			last, seen = out, p.seen
			switch {
			case p.code != exitOK:
				return p.code
			case ctx.Err() != nil:
				return stoppedBySignal(stderr)
			case !p.live && !forever:
				fmt.Fprintln(stderr, "berimbau tick: nothing taken here waits on the engine any more: every card is done, "+
					"waiting for a person or held (berimbau status shows which; tick --watch --forever stays and picks up your answer)")
				return exitOK
			case !p.live && !idle:
				idle = true
				fmt.Fprintf(stderr, "berimbau tick: idle: nothing taken here waits on the engine; polling every %s (Ctrl-C stops)\n", interval)
			}
		}
		sleep(ctx, interval)
		if ctx.Err() != nil {
			return stoppedBySignal(stderr)
		}
	}
}

func stoppedBySignal(stderr io.Writer) int {
	fmt.Fprintln(stderr, "berimbau tick: stopped; agents still running keep running, run berimbau tick or tick --watch again")
	return exitOK
}

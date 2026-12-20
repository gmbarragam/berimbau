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
	"berimbau/internal/machine"
	"berimbau/internal/spantrace"
	"berimbau/internal/state"
)

const (
	defaultInterval = 15 * time.Second
	minInterval     = time.Second
)

// watchFlags checks the flags of `tick --watch` and sets the default interval.
func (a *call) watchFlags() error {
	if !a.watch && (a.intervalSet || a.forever) {
		return errors.New("--interval and --forever only go with --watch")
	}
	return intervalFlag(a)
}

// waitsOnEngine reports whether tick still has something to do for a card taken
// here: it is idle, running or interrupted, with no hold but usage_wait, which time
// clears. Everything else needs a person (awaiting_human, a hold such as needs_take
// or no_active_flow, stopped, failed) or is over (done, cancelled). A card that
// passed its gate is idle until the next tick moves it, so approve keeps the watch
// alive.
func waitsOnEngine(v engine.View) bool {
	if v.Hold != nil && v.Hold.Reason != engine.HoldUsageWait {
		return false
	}
	switch v.Card.Status {
	case state.Idle, state.Running, state.Interrupted:
		return true
	}
	return false
}

// pause is the watch's sleep, which wakes on the wake file; a test uses a fake clock.
var pause = machine.Sleep

// watch runs ticks until nothing taken here waits on the engine, or a signal; with
// --forever only a signal or a failure ends it.
func watch(ctx context.Context, a call, stdout, stderr io.Writer, newRepo NewRepo) int {
	// Each tick is a root span, not a child of the command: a watch has no end to a trace.
	ctx, stop := signal.NotifyContext(spantrace.Detach(ctx), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A signal ends the watch between passes, never inside one: a cancelled tick could
	// do a side effect and fail to record its result.
	running := context.WithoutCancel(ctx)
	pass := func() (string, tickPass) {
		var out bytes.Buffer
		p := tickOnce(running, a.json, true, a.forever, &out, stderr, newRepo)
		if p.quiet {
			out.Reset()
		}
		return out.String(), p
	}
	poll := func() tickPass { return pollOnce(running, newRepo, stderr) }
	one := watchPass(ctx, a.interval, a.forever, pass, poll, stdout, stderr)
	var seen int64 // read before each pass: a write during it wakes the next sleep
	return runLoop(ctx, a.interval, func() (int, bool) { seen = machine.WakeStamp(); return one() },
		func(ctx context.Context, d time.Duration) { pause(ctx, d, seen) }, func() int { return stoppedBySignal(stderr) })
}

// watchPass is one pass of `tick --watch`: print what it did unless it is what the last
// pass printed. A signal ends it after the pass that is running; agents are detached.
// With forever, a pass that leaves nothing live makes the watch idle: it only polls,
// until the poll is live or sees a board the last pass did not.
func watchPass(ctx context.Context, interval time.Duration, forever bool,
	pass func() (string, tickPass), poll func() tickPass, stdout, stderr io.Writer) func() (int, bool) {
	last, seen, idle := "", "", false
	return func() (int, bool) {
		if idle {
			p := poll()
			switch {
			case p.code != exitOK:
				return p.code, true
			case ctx.Err() != nil:
				return stoppedBySignal(stderr), true
			case p.live:
				fmt.Fprintln(stderr, "berimbau tick: resuming: a card taken here waits on the engine again")
				// What the resumed card does may read as the last thing printed did.
				idle, last = false, ""
			case p.seen == seen:
				return exitOK, false
			}
		}
		out, p := pass()
		if out != "" && out != last {
			io.WriteString(stdout, out)
		}
		last, seen = out, p.seen
		switch {
		case p.code != exitOK:
			return p.code, true
		case ctx.Err() != nil:
			return stoppedBySignal(stderr), true
		case !p.live && !forever:
			fmt.Fprintln(stderr, "berimbau tick: nothing taken here waits on the engine any more: every card is done, "+
				"waiting for a person or held (berimbau status shows which; tick --watch --forever stays and picks up your answer)")
			return exitOK, true
		case !p.live && !idle:
			idle = true
			fmt.Fprintf(stderr, "berimbau tick: idle: nothing taken here waits on the engine; polling every %s (Ctrl-C stops)\n", interval)
		}
		return exitOK, false
	}
}

func stoppedBySignal(stderr io.Writer) int {
	fmt.Fprintln(stderr, "berimbau tick: stopped; agents still running keep running, run berimbau tick or tick --watch again")
	return exitOK
}

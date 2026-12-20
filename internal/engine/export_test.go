package engine

import (
	"context"
	"maps"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/notify"
	"berimbau/internal/state"
)

// SetHook makes e call f at each named point of a tick or a command. A test panics in
// f to crash there, or acts as another process there.
func SetHook(e *Engine, f func(point string)) { e.hook = f }

// SetCanRunTimeout shortens how long a can-run question may take.
func SetCanRunTimeout(c *CanRun, d time.Duration) { c.timeout = d }

// FreeToTake is the rule auto_take picks cards by.
var FreeToTake = freeToTake

var MayNotMove = (*Engine).mayNotMove

// RunsHere is runsHere: whether a running card takes this checkout's wip.
var RunsHere = runsHere

// Fits is Env.fits.
func (env Env) Fits(units int) bool { return env.fits(units) }

// DueEvent is one event a notifier pass still has to deliver.
type DueEvent struct {
	eventlog.Record
	About string
	Card  *state.Card
}

// DueEvents is what a pass of e would take as still to be delivered under cur.
func DueEvents(ctx context.Context, e *Engine, cur notify.Cursor) ([]DueEvent, error) {
	due, err := e.dueEvents(ctx, cur)
	var out []DueEvent
	for _, d := range due {
		out = append(out, DueEvent{d.Record, d.about(e.d.Config.Identity), d.card})
	}
	return out, err
}

// DisableLock lets several engines in one test act at once.
func DisableLock(e *Engine) { e.noLock = true }

// ActorOf is who e writes commands as, and from which checkout.
func ActorOf(e *Engine) event.Actor { return e.d.Actor }

// Change is a test-only command: it writes the event build makes, as Stop and Move do.
func Change(ctx context.Context, e *Engine, ref string, build func(*eventlog.Log, state.Card) (event.Event, error)) (state.Card, error) {
	return e.change(ctx, ref, build)
}

// SetFold replaces the fold the file of closed cards stores the output of, and returns
// what restores it.
func SetFold(f func(eventlog.History) state.Card) (restore func()) {
	old := foldFn
	foldFn = f
	return func() { foldFn = old }
}

// FixedHistory is the history FoldVersion hashes the folds of.
func FixedHistory() eventlog.History { return fixedHistory() }

// ReadLog is readLog: a job's stdout or stderr log.
var ReadLog = readLog

// FeedbackText is what a card's check feedback reads as in runs.
func FeedbackText(runs, card string, f state.Feedback) []byte { return feedbackText(runs, card, f) }

// LastHeld is how long e's last tick spent in each phase while holding its locks.
func LastHeld(e *Engine) map[string]time.Duration { return maps.Clone(e.lastTick.held) }

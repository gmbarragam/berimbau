package engine

import (
	"context"
	"maps"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// SetHook makes e call f at each named point of a tick or a command. A test panics in
// f to crash there, or acts as another process there.
func SetHook(e *Engine, f func(point string)) { e.hook = f }

// FreeToTake is the rule auto_take picks cards by.
var FreeToTake = freeToTake

var MayNotMove = (*Engine).mayNotMove

// RunsHere is runsHere: whether a running card takes this checkout's wip.
var RunsHere = runsHere

// Fits is Env.fits.
func (env Env) Fits(units int) bool { return env.fits(units) }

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

// FixedFold is what the real fold makes of the history FoldVersion hashes.
func FixedFold() state.Card { return state.Fold(fixedHistory()) }

// ReadLog is readLog: a job's stdout or stderr log.
var ReadLog = readLog

// FeedbackText is what a card's check feedback reads as in runs.
func FeedbackText(runs, card string, f state.Feedback) []byte { return feedbackText(runs, card, f) }

// LastHeld is how long e's last tick spent in each phase while holding its locks.
func LastHeld(e *Engine) map[string]time.Duration { return maps.Clone(e.lastTick.held) }

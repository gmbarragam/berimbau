// Package engine runs the board: the CLI commands that write one event each, and tick.
// Every write happens under the project lock, after a fold of the card.
package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/page"
	"berimbau/internal/state"
	"berimbau/internal/store"
)

const Version = "0.1.0"

// Signaler stops this checkout's live run once a stop, cancel or move is in the log
// (design §7.3: the event first, the signal second).
type Signaler interface {
	Signal(card string, run state.Run) error
}

type Deps struct {
	Pages      store.Pages
	IDs        ids.IDGen
	Clock      ids.Clock
	Flow       func() string // the .berimbau tree hash
	Config     *config.Config
	Root       string        // the project: the directory holding .berimbau/
	Board      *board.Board  // nil when board.toml does not load; New, Move and Tick need it
	Actor      event.Actor   // who runs commands; tick writes as the engine there. Open sets Actor.Checkout
	Supervisor []string      // the command that is `berimbau __run`; tick appends the run directory
	Signaler   Signaler      // nil: the run's supervisor, through supervise.Signal
	LockWait   time.Duration // how long a command waits for the project lock; 0 means 15 s
}

type Engine struct {
	d      Deps
	hook   func(point string) // tests: crash injection and interleavings
	noLock bool               // tests: several engines at once
}

func Open(d Deps) *Engine {
	if d.LockWait == 0 {
		d.LockWait = 15 * time.Second
	}
	if d.Signaler == nil {
		d.Signaler = supervisors{runs: runsDir(d.Root)}
	}
	d.Actor.Checkout = checkoutID(d.Actor.Machine, d.Root)
	return &Engine{d: d}
}

// checkoutID names the checkout at root on this machine. It is derived, not stored, so
// it survives a wiped runs directory; two checkouts that share a store under one
// machine name still get different ids.
func checkoutID(machine, root string) string {
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	sum := sha256.Sum256([]byte(machine + "\x00" + root))
	return hex.EncodeToString(sum[:8])
}

// View is a card with the log it was folded from.
type View struct {
	Card    state.Card
	Records []eventlog.Record
	Skipped []eventlog.Skip
}

// New creates a card in the board's first step.
func (e *Engine) New(ctx context.Context, title, body string) (state.Card, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return state.Card{}, fmt.Errorf("a card needs a title")
	}
	unlock, err := e.lock(e.d.LockWait)
	if err != nil {
		return state.Card{}, err
	}
	defer unlock()
	l := e.writer()
	first := e.d.Board.Steps[0]
	text := map[string]string{"title": title}
	if body != "" {
		text["body"] = body
	}
	ev := l.NewEvent("", "", event.CardCreated, first.ID, nil, event.CardCreatedData{Step: first.ID, StepOwner: first.Owner}, text)
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, err
	}
	return e.fold(ctx, l, ev.Card)
}

// Move sends the card to a step, re-entering it when it is the card's own step.
func (e *Engine) Move(ctx context.Context, ref, to, reason string) (state.Card, error) {
	st, ok := e.d.Board.Step(to)
	if !ok {
		return state.Card{}, fmt.Errorf("no step %q in the board (steps: %s)", to, strings.Join(e.d.Board.StepIDs(), ", "))
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		d := event.MovedData{From: c.Step, To: to, StepOwner: st.Owner}
		return l.NewEvent(c.ID, c.Head, event.Moved, to, nil, d, reasonText(reason)), nil
	})
}

// Stop pauses the card in its step; `move` resumes it.
func (e *Engine) Stop(ctx context.Context, ref, reason string) (state.Card, error) {
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		switch c.Status {
		case state.Stopped, state.Failed, state.Done:
			return event.Event{}, fmt.Errorf("card %s is %s: nothing to stop", c.ID, c.Status)
		}
		run := activeRun(c)
		return l.NewEvent(c.ID, c.Head, event.Stopped, c.Step, run, event.StoppedData{Run: run}, reasonText(reason)), nil
	})
}

// Cancel closes the card for good.
func (e *Engine) Cancel(ctx context.Context, ref, reason string) (state.Card, error) {
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		run := activeRun(c)
		return l.NewEvent(c.ID, c.Head, event.Cancelled, c.Step, run, event.CancelledData{Run: run}, reasonText(reason)), nil
	})
}

// Status folds every card, in id order.
func (e *Engine) Status(ctx context.Context) ([]state.Card, error) {
	hs, err := e.log().LoadAll(ctx)
	if err != nil {
		return nil, err
	}
	cards := make([]state.Card, len(hs))
	for i, h := range hs {
		cards[i] = state.Fold(h)
	}
	return cards, nil
}

// Card folds one card; ref is its id or a unique prefix of it.
func (e *Engine) Card(ctx context.Context, ref string) (View, error) {
	l := e.log()
	id, err := e.resolve(ctx, ref)
	if err != nil {
		return View{}, err
	}
	h, err := l.Load(ctx, id)
	if err != nil {
		return View{}, err
	}
	return View{Card: state.Fold(h), Records: h.Records, Skipped: h.Skipped}, nil
}

// change writes the one event build makes from the folded card, under the lock. When
// the event took this checkout's active run away, it then signals that run; either way
// it stops the check jobs the card no longer waits on.
func (e *Engine) change(ctx context.Context, ref string, build func(*eventlog.Log, state.Card) (event.Event, error)) (state.Card, error) {
	unlock, err := e.lock(e.d.LockWait)
	if err != nil {
		return state.Card{}, err
	}
	defer unlock()
	l := e.writer()
	id, err := e.resolve(ctx, ref)
	if err != nil {
		return state.Card{}, err
	}
	c, err := e.fold(ctx, l, id)
	if err != nil {
		return state.Card{}, err
	}
	if c.Status == state.Cancelled {
		return state.Card{}, fmt.Errorf("card %s is cancelled", c.ID)
	}
	ev, err := build(l, c)
	if err != nil {
		return state.Card{}, err
	}
	if err := l.Append(ctx, ev); err != nil {
		return state.Card{}, err
	}
	after, err := e.fold(ctx, l, id)
	if err != nil {
		return state.Card{}, err
	}
	e.at("before signal")
	if r := c.Active; r != nil && r.Checkout == e.d.Actor.Checkout && (after.Active == nil || after.Active.ID != r.ID) {
		if err := e.d.Signaler.Signal(c.ID, *r); err != nil {
			return after, fmt.Errorf("%s is recorded, but signalling run %s failed (the next tick retries): %w", ev.Kind, r.ID, err)
		}
	}
	if err := e.dropStaleJobs(after); err != nil {
		return after, fmt.Errorf("%s is recorded, but stopping its check jobs failed (the next tick retries): %w", ev.Kind, err)
	}
	return after, nil
}

// dropStaleJobs stops and removes the check jobs in this checkout that c no longer
// waits on, as Decide's row 0 does.
func (e *Engine) dropStaleJobs(c state.Card) error {
	runs := runsDir(e.d.Root)
	jobs, err := readJobs(cardJobs(runs, c.ID))
	if err != nil {
		return err
	}
	for _, d := range staleJobs(c, Facts{Now: e.d.Clock.Now(), Jobs: jobs}) {
		if err := dropJob(jobDir(runs, c.ID, d.Job), d.Proc); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) fold(ctx context.Context, l *eventlog.Log, card string) (state.Card, error) {
	h, err := l.Load(ctx, card)
	if err != nil {
		return state.Card{}, err
	}
	return state.Fold(h), nil
}

// resolve turns a card id, or a unique prefix of one, into the card id.
func (e *Engine) resolve(ctx context.Context, ref string) (string, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return "", fmt.Errorf("no card given")
	}
	rows, err := e.d.Pages.List(ctx)
	if err != nil {
		return "", err
	}
	var found []string
	for _, r := range rows {
		card, _, _, ok := page.ParsePath(r.Path)
		if ok && strings.HasPrefix(card, ref) && (len(found) == 0 || found[len(found)-1] != card) {
			found = append(found, card)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no card %q", ref)
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("card %q is ambiguous: %s", ref, strings.Join(found, ", "))
}

func (e *Engine) log() *eventlog.Log {
	return &eventlog.Log{Pages: e.d.Pages, IDs: e.d.IDs, Clock: e.d.Clock, Actor: e.d.Actor, Engine: Version}
}

func (e *Engine) writer() *eventlog.Log {
	l := e.log()
	l.Flow = e.d.Flow()
	return l
}

func (e *Engine) lock(wait time.Duration) (func(), error) {
	if e.noLock {
		return func() {}, nil
	}
	return lock(filepath.Join(runsDir(e.d.Root), ".lock"), wait)
}

func (e *Engine) at(point string) {
	if e.hook != nil {
		e.hook(point)
	}
}

func runsDir(root string) string { return filepath.Join(root, ".berimbau", "runs") }

func activeRun(c state.Card) *string {
	if c.Active == nil {
		return nil
	}
	return &c.Active.ID
}

func reasonText(reason string) map[string]string {
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil
	}
	return map[string]string{"reason": reason}
}

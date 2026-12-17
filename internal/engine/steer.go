package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// A run's steer directory holds one file per message, <steered event id>.txt, so lexical
// order is send order. The runner moves a message it delivered to steerDelivered.
const (
	steerDir       = "steer"
	steerDelivered = "delivered"
	steerExt       = ".txt"
)

// MaxSteer is the longest message Steer takes.
const MaxSteer = 8 << 10

// SteerResult is what became of a steer message.
type SteerResult struct {
	Card state.Card
	Run  string // the run the message was written for, "" when it waits for the next one
	When string // the steer value of that run's progress.json, "" when it says none
}

// Steer records a person's message for a card's agent and, when the card's run is in this
// checkout, writes it where the runner finds it. It never signals or ends a run. An empty
// ref means the only card with a run in this checkout.
func (e *Engine) Steer(ctx context.Context, ref, text string) (SteerResult, error) {
	switch {
	case strings.TrimSpace(text) == "":
		return SteerResult{}, errors.New("the message is empty")
	case len(text) > MaxSteer:
		return SteerResult{}, fmt.Errorf("the message has %d bytes; the most is %d", len(text), MaxSteer)
	}
	if ref == "" {
		id, err := e.onlyRunning(ctx)
		if err != nil {
			return SteerResult{}, err
		}
		ref = id
	}
	var id, run string
	after, err := e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		if c.Status == state.Done {
			return event.Event{}, fmt.Errorf("card %s is done: no run will read a message", c.ID)
		}
		var d event.SteeredData
		if c.Active != nil {
			d.Run = c.Active.ID
		}
		run = d.Run
		ev := l.NewEvent(c.ID, c.Head, event.Steered, c.Step, activeRun(c), d, map[string]string{"message": text})
		id = ev.ID
		return ev, nil
	})
	res := SteerResult{Card: after}
	if err != nil {
		return res, err
	}
	if a := after.Active; a == nil || a.ID != run || a.Checkout != e.d.Actor.Checkout {
		return res, nil
	}
	dir := filepath.Join(runsDir(e.d.Root), after.ID, run)
	if err := writeSteer(filepath.Join(dir, steerDir), id, text); err != nil {
		return res, fmt.Errorf("the message is recorded and will reach a later run, but writing it for run %s failed: %w", run, err)
	}
	res.Run = run
	var progress struct{ Steer any }
	if json.Unmarshal(contract.ReadProgress(dir), &progress) == nil {
		res.When, _ = progress.Steer.(string)
	}
	return res, nil
}

// onlyRunning is the id of the one card with an active run in this checkout.
func (e *Engine) onlyRunning(ctx context.Context) (string, error) {
	views, err := e.Status(ctx)
	if err != nil {
		return "", err
	}
	var ids []string
	for _, v := range views {
		if r := v.Card.Active; r != nil && r.Checkout == e.d.Actor.Checkout {
			ids = append(ids, v.Card.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", errors.New("no card has a run in this checkout: name the card")
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("several cards have a run here, name one: %s", strings.Join(ids, ", "))
}

// writeSteer writes the message through a dot file, which readers ignore.
func writeSteer(dir, id, text string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+id+".tmp")
	if err := os.WriteFile(tmp, []byte(text), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, id+steerExt))
}

// maxFed bounds the messages of one BERIMBAU_FEEDBACK: a runner keeps only the tail of a
// long one, so a message cut off it would be dropped unread by the run's answer.
const maxFed = 40 << 10

// fed is the oldest pending messages that fit in one feedback; the rest wait for a later run.
func fed(pending []state.Steer) []state.Steer {
	size := 0
	for i, s := range pending {
		if size += len(s.Text) + 2; size > maxFed {
			return pending[:i]
		}
	}
	return pending
}

func steerIDs(steers []state.Steer) []string {
	var out []string
	for _, s := range steers {
		out = append(out, s.ID)
	}
	return out
}

// delivered fills d.SteerDelivered from the messages the runner of run moved to delivered/,
// and returns the card to end the run on. The card is folded again when there are any: a
// message sent since c was read may be among them, and the record must come after it.
func (t *ticker) delivered(ctx context.Context, c state.Card, run string, d *event.RunEndedData) (state.Card, error) {
	entries, err := os.ReadDir(filepath.Join(t.runDir(c.ID, run), steerDir, steerDelivered))
	if errors.Is(err, fs.ErrNotExist) || len(entries) == 0 && err == nil {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	now, err := t.fold(ctx, c.ID)
	if err != nil {
		return c, err
	}
	for _, id := range steerIDs(now.Steers) {
		if slices.ContainsFunc(entries, func(f fs.DirEntry) bool { return f.Name() == id+steerExt }) {
			d.SteerDelivered = append(d.SteerDelivered, id)
		}
	}
	return now, nil
}

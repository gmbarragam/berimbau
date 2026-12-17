package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/board"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/page"
	"berimbau/internal/state"
)

// Approve passes the gate the card waits at, or answers an agent that ended with
// needs_human: the step goes on into its exit checks as if the run had succeeded
// (the step's own gate still applies after them). It reads no board: the consenting checkout's tick makes the move,
// under its holds.
func (e *Engine) Approve(ctx context.Context, ref, note string) (state.Card, error) {
	return e.ApproveAnswered(ctx, ref, note, "")
}

// ApproveAnswered is Approve recording who the caller says answered, "" for nobody
// else. The name is shown beside the actor and enters no check: mayDecide sees the
// actor alone.
func (e *Engine) ApproveAnswered(ctx context.Context, ref, note, answeredBy string) (state.Card, error) {
	if err := checkAnsweredBy(answeredBy); err != nil {
		return state.Card{}, err
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		if !c.AtGate() && !c.AgentNeedsHuman() {
			return event.Event{}, fmt.Errorf("card %s is %s: there is no gate to approve", c.ID, statusText(c))
		}
		if err := e.mayDecide(c); err != nil {
			return event.Event{}, err
		}
		d := event.ApprovedData{Epoch: c.Epoch, AnsweredBy: answeredBy}
		if r := c.LastRun; r != nil {
			id := r.ID
			d.Run = &id
			if r.Ended != nil {
				d.FingerprintHex = r.Ended.FingerprintHex
			}
		}
		return l.NewEvent(c.ID, c.Head, event.Approved, c.Step, d.Run, d, textOf("note", strings.TrimSpace(note))), nil
	})
}

// Waiting is the id of the one card that waits for me, for a command that may leave
// the card out. It errors for none and for several.
func (e *Engine) Waiting(ctx context.Context) (string, error) {
	items, err := e.Inbox(ctx)
	if err != nil {
		return "", err
	}
	var ids []string
	for _, it := range items {
		// An item with no card is about the board: there is no card to name.
		if it.Card != "" && !slices.Contains(ids, it.Card) {
			ids = append(ids, it.Card)
		}
	}
	switch len(ids) {
	case 0:
		return "", errors.New("no card waits for you: name one")
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%d cards wait for you (%s): name one", len(ids), strings.Join(ids, ", "))
}

// IsCard reports whether ref is the id or a unique prefix of a card.
func (e *Engine) IsCard(ctx context.Context, ref string) bool {
	_, err := e.log().Resolve(ctx, ref)
	return err == nil
}

// Back sends the card back into a step, its own by default, with reason as the
// agent's feedback. A running card is stopped the way `stop` stops it: the event
// first, then change signals the run. A done card reopens into the last step it
// visited that has an agent, since a done card usually sits on a checks-only last
// step. The feedback file is written before the event, as a failing check's is
// (recordCheck): a crash between them leaves an unused file.
func (e *Engine) Back(ctx context.Context, ref, reason, to string) (state.Card, error) {
	return e.BackAnswered(ctx, ref, reason, to, "")
}

// BackAnswered is Back recording who the caller says answered, as ApproveAnswered does.
func (e *Engine) BackAnswered(ctx context.Context, ref, reason, to, answeredBy string) (state.Card, error) {
	if err := checkAnsweredBy(answeredBy); err != nil {
		return state.Card{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return state.Card{}, errors.New("a reason is required")
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		switch c.Status {
		case state.AwaitingHuman, state.Failed, state.Done, state.Running, state.Idle, state.Interrupted:
		default:
			return event.Event{}, fmt.Errorf("card %s is %s: nothing to send back (use `move` for a stopped card)", c.ID, statusText(c))
		}
		if err := e.mayDecide(c); err != nil {
			return event.Event{}, err
		}
		if c.Status == state.Done && to == "" {
			to = e.lastAgentStep(c)
		}
		to = cmp.Or(to, c.Step)
		st, ok := e.d.Board.Step(to)
		switch {
		case !ok:
			return event.Event{}, fmt.Errorf("step %s is not on the board", to)
		case len(st.Agents) == 0:
			return event.Event{}, fmt.Errorf("step %s has no agent to redo the work: use --to <step>", to)
		}
		d := event.RejectedData{Epoch: c.Epoch, From: c.Step, To: to, StepOwner: st.Owner, Role: st.Role, AnsweredBy: answeredBy}
		ev := l.NewEvent(c.ID, c.Head, event.Rejected, to, nil, d, map[string]string{"reason": reason})
		path := feedbackFile(runsDir(e.d.Root), c.ID, ev.ID)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return event.Event{}, err
		}
		if err := os.WriteFile(path, []byte(reason), 0o600); err != nil {
			return event.Event{}, err
		}
		e.at("before rejected")
		return ev, nil
	})
}

func checkAnsweredBy(name string) error {
	if name == "" {
		return nil
	}
	return page.CallerText("answered-by", "answered_by", name)
}

// lastAgentStep is the latest step the card visited that has an agent, or its own step.
func (e *Engine) lastAgentStep(c state.Card) string {
	for _, id := range slices.Backward(c.Visited) {
		if st, ok := e.d.Board.Step(id); ok && len(st.Agents) > 0 {
			return id
		}
	}
	return c.Step
}

// Assign makes to the card's owner or, with step, this visit's assignee; to "none"
// clears it. Assigning never starts anything.
func (e *Engine) Assign(ctx context.Context, ref, to string, step bool) (state.Card, error) {
	login := ""
	if to != "none" {
		login = to
		if !strings.HasPrefix(login, "github:") {
			login = "github:" + login
		}
		if !board.ValidOwner(login) {
			return state.Card{}, fmt.Errorf("%s is not github:<login>", to)
		}
	}
	scope := "card"
	if step {
		scope = "step"
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		switch {
		case c.Phase == state.Closed:
			return event.Event{}, fmt.Errorf("card %s is %s", c.ID, c.Status)
		case !c.MayDecide(e.d.Actor.ID):
			return event.Event{}, fmt.Errorf("card %s belongs to %s: only they can reassign it", c.ID, c.EffectiveOwner())
		}
		d := event.AssignedData{To: login, Scope: scope, Epoch: c.Epoch}
		return l.NewEvent(c.ID, c.Head, event.Assigned, c.Step, nil, d, nil), nil
	})
}

// mayDecide refuses a person who is not the card's effective owner, as the fold would.
func (e *Engine) mayDecide(c state.Card) error {
	if c.MayDecide(e.d.Actor.ID) {
		return nil
	}
	return fmt.Errorf("the gate of step %s belongs to %s; you are %s", c.Step, c.EffectiveOwner(), e.d.Actor.ID)
}

func statusText(c state.Card) string {
	if c.Reason == "" {
		return string(c.Status)
	}
	return fmt.Sprintf("%s (%s)", c.Status, c.Reason)
}

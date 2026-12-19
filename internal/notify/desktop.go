package notify

// The desktop notification of `berimbau notify-desktop`: the text made of a notifier
// payload, and the program of each system that shows it.

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/spantrace"
	"berimbau/internal/state"
)

// desktopPayload is what Message reads of a notifier payload.
type desktopPayload struct {
	Card *struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Step   string `json:"step"`
		Status string `json:"status"`
		Reason string `json:"reason"`
		Detail string `json:"detail"`
	} `json:"card"`
	Event struct {
		Kind event.Kind `json:"kind"`
		Data struct {
			Outcome  string `json:"outcome"`
			Upstream string `json:"upstream"`
			Commits  int    `json:"commits"`
		} `json:"data"`
	} `json:"event"`
}

// Message is the notification for a notifier payload. ok is false when it asks nothing
// of the person: a run that did not end in needs_human, a card already answered, or a
// kind that is none of parked, run_ended, assigned and flow_behind.
func Message(payload []byte) (title, body string, ok bool, err error) {
	var p desktopPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", "", false, fmt.Errorf("the payload on stdin is not JSON: %w", err)
	}
	kind, data, c := p.Event.Kind, p.Event.Data, p.Card
	switch kind {
	case event.FlowBehind:
		return "berimbau: flow behind",
			fmt.Sprintf("%s is %d commit(s) ahead of the board's flow\nberimbau update", data.Upstream, data.Commits), true, nil
	case event.RunEnded:
		if data.Outcome != "needs_human" {
			return "", "", false, nil
		}
	case event.Parked, event.Assigned:
	case "":
		return "", "", false, fmt.Errorf("the payload on stdin has no event.kind")
	default:
		return "", "", false, nil
	}
	if c == nil {
		return "", "", false, fmt.Errorf("the payload on stdin has no card for a %s event", kind)
	}
	if kind != event.Assigned && c.Status != string(state.AwaitingHuman) && c.Status != string(state.Failed) {
		return "", "", false, nil
	}

	question := c.Detail
	if question == "" {
		question = "step " + c.Step
		if c.Reason != "" {
			question = c.Reason + " at " + question
		}
	}
	command := "berimbau card " + c.ID
	back := "berimbau back " + c.ID + ` "reason"`
	switch {
	case kind == event.Assigned:
		command = "berimbau take " + c.ID
	case c.Reason == state.ReasonGate || c.Reason == state.ReasonAgentNeedsHuman:
		command = "berimbau ok " + c.ID + " or " + back
	// ok is refused on these, and back is what `berimbau help cards` says to do. An
	// empty reason is an exit check that needs a person.
	case c.Reason == "" || c.Reason == "attempts_exhausted" || c.Reason == "not_yet_repeated":
		command = back
	}
	return "berimbau: " + c.Title, c.ID + "\n" + question + "\n" + command, true, nil
}

// desktopPrograms is the program that shows a notification, by GOOS.
var desktopPrograms = map[string]string{"linux": "notify-send", "darwin": "osascript"}

// Desktop is the program that shows notifications on goos, when it is on PATH.
func Desktop(goos string) (program string, ok bool) {
	program = desktopPrograms[goos]
	if program == "" {
		return "", false
	}
	if _, err := exec.LookPath(program); err != nil {
		return "", false
	}
	return program, true
}

// markup escapes what notification daemons read as markup in a body.
var markup = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// Show shows one notification. title and body are only ever arguments of the program:
// no shell and no script source holds them.
func Show(ctx context.Context, goos, title, body string) error {
	program, ok := Desktop(goos)
	if !ok {
		if desktopPrograms[goos] == "" {
			return fmt.Errorf("there are no desktop notifications for %s", goos)
		}
		return fmt.Errorf("%s is not on PATH", desktopPrograms[goos])
	}
	args := []string{"--", title, markup.Replace(body)}
	if goos == "darwin" {
		args = []string{"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run", title, body}
	}
	_, sp := spantrace.Start(ctx, spantrace.NotifyProcess)
	out, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	sp.Add(spantrace.Exit, spantrace.ExitCode(err))
	sp.End()
	if err != nil {
		said, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
		if said != "" {
			return fmt.Errorf("%s: %w: %s", program, err, said)
		}
		return fmt.Errorf("%s: %w", program, err)
	}
	return nil
}

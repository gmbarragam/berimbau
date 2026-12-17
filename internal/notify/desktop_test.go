package notify_test

import (
	"encoding/json"
	"strings"
	"testing"

	"berimbau/internal/notify"
)

// payload is a notifier payload of kind for a card 01c titled "Fix it" at step plan.
func payload(t *testing.T, kind, outcome, status, reason, detail string) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"event": map[string]any{"kind": kind, "data": map[string]any{"outcome": outcome}},
		"card": map[string]any{"id": "01c", "title": "Fix it", "step": "plan",
			"status": status, "reason": reason, "detail": detail},
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func message(t *testing.T, p []byte) (title, body string, ok bool) {
	t.Helper()
	title, body, ok, err := notify.Message(p)
	if err != nil {
		t.Fatal(err)
	}
	return title, body, ok
}

const okOrBack = `berimbau ok 01c or berimbau back 01c "reason"`

func TestDesktopMessageGate(t *testing.T) {
	title, body, ok := message(t, payload(t, "parked", "", "awaiting_human", "gate", "ship it?"))
	if want := "01c\nship it?\n" + okOrBack; !ok || title != "berimbau: Fix it" || body != want {
		t.Errorf("got %q %q %v, want body %q", title, body, ok, want)
	}
	for reason, command := range map[string]string{
		"attempts_exhausted": `berimbau back 01c "reason"`,
		"not_yet_repeated":   `berimbau back 01c "reason"`,
		"board_changed":      "berimbau card 01c",
		"too_heavy":          "berimbau card 01c",
	} {
		if _, body, _ := message(t, payload(t, "parked", "", "failed", reason, "d")); body != "01c\nd\n"+command {
			t.Errorf("%s: body %q, want the command %q", reason, body, command)
		}
	}
}

func TestDesktopMessageNeedsHuman(t *testing.T) {
	_, body, ok := message(t, payload(t, "run_ended", "needs_human", "awaiting_human", "agent_needs_human", "which db?"))
	if want := "01c\nwhich db?\n" + okOrBack; !ok || body != want {
		t.Errorf("got %q %v, want %q", body, ok, want)
	}
}

func TestDesktopMessageSilent(t *testing.T) {
	for name, p := range map[string][]byte{
		"run done":       payload(t, "run_ended", "done", "awaiting_human", "gate", ""),
		"run not_yet":    payload(t, "run_ended", "not_yet", "awaiting_human", "gate", ""),
		"run failed":     payload(t, "run_ended", "failed", "failed", "attempts_exhausted", ""),
		"answered":       payload(t, "parked", "", "idle", "", ""),
		"answered run":   payload(t, "run_ended", "needs_human", "running", "", ""),
		"card_done":      payload(t, "card_done", "", "done", "", ""),
		"a person's own": payload(t, "stopped", "", "awaiting_human", "gate", ""),
	} {
		if title, body, ok := message(t, p); ok {
			t.Errorf("%s: shows %q %q", name, title, body)
		}
	}
}

func TestDesktopMessageAssignedAndFlowBehind(t *testing.T) {
	_, body, ok := message(t, payload(t, "assigned", "", "idle", "", ""))
	if want := "01c\nstep plan\nberimbau take 01c"; !ok || body != want {
		t.Errorf("assigned: got %q %v, want %q", body, ok, want)
	}
	title, body, ok := message(t, []byte(`{"card":null,"event":{"kind":"flow_behind","data":{"upstream":"origin/main","commits":3}}}`))
	if !ok || title != "berimbau: flow behind" || !strings.Contains(body, "origin/main is 3 commit(s) ahead") ||
		!strings.HasSuffix(body, "\nberimbau update") {
		t.Errorf("flow_behind: got %q %q %v", title, body, ok)
	}
}

func TestDesktopMessageEmptyAndBad(t *testing.T) {
	_, body, _ := message(t, payload(t, "parked", "", "awaiting_human", "too_heavy", ""))
	if want := "01c\ntoo_heavy at step plan\nberimbau card 01c"; body != want {
		t.Errorf("empty detail: got %q, want %q", body, want)
	}
	for _, bad := range []string{"", "{", "{}", `{"event":{"kind":"parked"}}`} {
		if _, _, ok, err := notify.Message([]byte(bad)); err == nil || ok {
			t.Errorf("Message(%q) = ok %v, err %v; want an error", bad, ok, err)
		}
	}
}

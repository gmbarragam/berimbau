package engine_test

import (
	"encoding/json"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

// TestNotifyPayloadDetail: the card.detail a notifier reads is the Detail of the card's
// inbox item, for a gate park and for a run that ended in needs_human.
func TestNotifyPayloadDetail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		board string
		files map[string]string
		kind  event.Kind
		until func(state.Card) bool
	}{
		"gate": {gated, map[string]string{"agents/work": "true", "agents/ship": "true"}, event.Parked, atGate},
		"needs_human": {"[[step]]\nid = \"fix\"\nagents = [{ name = \"ask\" }]\n",
			map[string]string{"agents/ask": `printf '%s' '{"text":{"summary":"which database?\nmore"}}' > "$BERIMBAU_RUN_DIR/meta.json"; exit 76`}, event.RunEnded,
			func(c state.Card) bool { return c.AgentNeedsHuman() && len(c.Open) == 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, c.board, c.files)
			b.deps.Config.Notifiers = append(b.deps.Config.Notifiers, b.notifier("desk", c.kind))
			b.pass(b.deps)
			card := b.until(b.newCard("").ID, name, c.until)
			b.pass(b.deps)

			items, err := b.engine().Inbox(ctx)
			if err != nil || len(items) != 1 {
				t.Fatalf("inbox: %+v %v", items, err)
			}
			var p struct {
				Card struct {
					ID     string  `json:"id"`
					Detail *string `json:"detail"`
				} `json:"card"`
			}
			line, _, _ := strings.Cut(b.read("desk"), "\n")
			if err := json.Unmarshal([]byte(line), &p); err != nil {
				t.Fatalf("desk read %q: %v", line, err)
			}
			if p.Card.ID != card.ID || p.Card.Detail == nil || *p.Card.Detail != items[0].Detail {
				t.Fatalf("payload %s, want detail %q", line, items[0].Detail)
			}
			if c.kind == event.RunEnded && items[0].Detail != "which database?" {
				t.Errorf("detail = %q, want the agent's question", items[0].Detail)
			}
		})
	}
}

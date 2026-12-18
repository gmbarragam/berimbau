package engine_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// metaJSON is a meta.json whose text and models overflow every cap, with one byte
// that is not UTF-8 in changes.
func metaJSON(t *testing.T) []byte {
	t.Helper()
	var models []map[string]any
	for i, name := range []string{"claude-opus-5", "Bad Model", "sk-abcdefghijklmnopqrstuvwx", "m3", "m4", "m5", "m6", "m7", "m8"} {
		models = append(models, map[string]any{"model": name, "tokens_in": i, "cost": 0.5})
	}
	models[0]["role"] = "scribe"
	models[3]["role"] = "Bad Role"
	b, err := json.Marshal(map[string]any{
		"usage":  map[string]any{"model": "Bad Model", "tokens_in": 99},
		"models": models,
		"text": map[string]any{
			"summary":   "x" + strings.Repeat("é", 5000),
			"decisions": "D1\nD2",
			"changes":   "CHANGES",
			"card":      strings.Repeat("c", 70000),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.Replace(string(b), "CHANGES", "ok \xff", 1))
}

// Caps derived from the rule: summary, decisions and changes 8 KiB, card 64 KiB, cut
// at a rune boundary and marked.
var (
	wantSummary = "x" + strings.Repeat("é", 4095) + "\n[truncated]" // 8191 bytes: 8192 would split an é
	wantCard    = strings.Repeat("c", 64<<10) + "\n[truncated]"
	wantText    = map[string]string{"summary": wantSummary, "decisions": "D1\nD2", "changes": "ok �", "card": wantCard}
	wantModels  = []string{"claude-opus-5", "", "", "m3", "m4", "m5", "m6", "m7"}
	wantRoles   = []string{"scribe", "", "", "", "", "", "", ""}
)

func endedRecords(b *bench, card string) []eventlog.Record {
	var out []eventlog.Record
	for _, r := range b.view(card).Records {
		if r.Kind == event.RunEnded {
			out = append(out, r)
		}
	}
	return out
}

func checkRecord(t *testing.T, r eventlog.Record) {
	t.Helper()
	for name, want := range wantText {
		if got := r.Text[name]; got != want {
			t.Errorf("run_ended text %s: %d bytes %.40q..., want %d bytes %.40q...", name, len(got), got, len(want), want)
		}
	}
	var d event.RunEndedData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		t.Fatal(err)
	}
	var names, roles []string
	for i, m := range d.Models {
		names, roles = append(names, m.Model), append(roles, m.Role)
		if m.TokensIn != int64(i) || m.Cost != 0.5 {
			t.Errorf("models[%d] = %+v, want its numbers kept", i, m)
		}
	}
	if !slices.Equal(names, wantModels) {
		t.Errorf("run_ended models %q, want %q", names, wantModels)
	}
	if !slices.Equal(roles, wantRoles) {
		t.Errorf("run_ended roles %q, want %q", roles, wantRoles)
	}
	if d.Usage == nil || d.Usage.Model != "" || d.Usage.TokensIn != 99 {
		t.Errorf("run_ended usage %+v", d.Usage)
	}
}

// A plan agent leaves text and models in meta.json; run_ended stores them capped and
// filtered, the card's body becomes the task, and the next step's agent reads it. A
// crash just before run_ended writes the same record from the same meta.json.
func TestRunTextAndModelsReachRunEndedAndTheCard(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"", "before run_ended"} {
		t.Run("crash at "+point, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, twoSteps, map[string]string{"agents/ok": `
if [ "$BERIMBAU_STEP" = plan ]; then cp "$OUT/meta.json" "$BERIMBAU_RUN_DIR/meta.json"; else cp "$BERIMBAU_CARD" "$OUT/seen"; fi`})
			write(t, filepath.Join(b.out, "meta.json"), string(metaJSON(t)))
			var hit atomic.Bool
			b.hook = func(p string) {
				if p == point && hit.CompareAndSwap(false, true) {
					panic(crash(p))
				}
			}
			c := b.newCard("the request")
			got := b.settle(c.ID)
			if point != "" && !hit.Load() {
				t.Fatalf("never reached %q", point)
			}
			ended := endedRecords(b, c.ID)
			if got.Status != state.Done || len(ended) != 2 {
				t.Fatalf("card %+v, %d run_ended", got, len(ended))
			}
			checkRecord(t, ended[0])
			if got.Body != wantCard {
				t.Errorf("card body is %d bytes, want the plan's capped task", len(got.Body))
			}
			if seen := b.read("seen"); seen != "a card\n\n"+wantCard {
				t.Errorf("the build agent's card.md is %d bytes %.20q, want the title and the plan's task", len(seen), seen)
			}
		})
	}
}

// A stopped run that already wrote meta.json keeps its text and models in the
// run_ended its CloseOrphan writes, and its task does not replace the body.
func TestStoppedRunKeepsItsText(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": `
cp "$OUT/meta.json" "$BERIMBAU_RUN_DIR/meta.json"
echo ready > "$OUT/ready"
exec sleep 30`})
	write(t, filepath.Join(b.out, "meta.json"), string(metaJSON(t)))
	c := b.newCard("the request")
	b.until(c.ID, "a running agent", agentRunning)
	b.waitFor("ready")
	if _, err := b.engine().Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	got := b.until(c.ID, "stopped", is(state.Stopped))
	ended := endedRecords(b, c.ID)
	if len(ended) != 1 {
		t.Fatalf("%d run_ended", len(ended))
	}
	if o := outcomes(t, b.view(c.ID)); !slices.Equal(o, []string{"stopped"}) {
		t.Fatalf("outcomes %v", o)
	}
	checkRecord(t, ended[0])
	if got.Body != "the request" {
		t.Errorf("a stopped run's task replaced the body: %.40q", got.Body)
	}
}

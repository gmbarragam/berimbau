package engine_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

const progress = `{"line":"turn 3 · Bash · ~4k in","turns":3}`

// A running agent's progress.json shows in Status and Card of its checkout, and only
// there; a malformed one shows nothing; once the run ends there is none.
func TestProgressOfTheActiveRunHere(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": `
cp "$OUT/progress.json" "$BERIMBAU_RUN_DIR/progress.json"
echo ready > "$OUT/ready"
exec sleep 30`})
	other := b.checkout()
	write(t, filepath.Join(b.out, "progress.json"), progress)
	c := b.newCard("the request")
	run := b.until(c.ID, "a running agent", agentRunning).Active
	b.waitFor("ready")
	runDir := filepath.Join(b.root, ".berimbau", "runs", c.ID, run.ID)

	shown := func(e *engine.Engine) (status, card string) {
		t.Helper()
		views, err := e.Status(ctx)
		if err != nil || len(views) != 1 {
			t.Fatalf("Status = %d views, %v", len(views), err)
		}
		v, err := e.Card(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		return string(views[0].Progress), string(v.Progress)
	}
	if s, v := shown(b.engine()); s != progress || v != progress {
		t.Fatalf("progress in Status %q and Card %q, want %q", s, v, progress)
	}

	write(t, filepath.Join(other.Root, ".berimbau", "runs", c.ID, run.ID, "progress.json"), progress)
	if s, v := shown(engine.Open(other)); s != "" || v != "" {
		t.Fatalf("another checkout shows the run's progress: Status %q, Card %q", s, v)
	}

	write(t, filepath.Join(runDir, "progress.json"), `{"line":"tu`)
	if s, v := shown(b.engine()); s != "" || v != "" {
		t.Fatalf("a torn progress.json shows: Status %q, Card %q", s, v)
	}

	write(t, filepath.Join(runDir, "progress.json"), progress)
	if _, err := b.engine().Stop(ctx, c.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.until(c.ID, "stopped", is(state.Stopped))
	if s, v := shown(b.engine()); s != "" || v != "" {
		t.Fatalf("an ended run's progress shows: Status %q, Card %q", s, v)
	}
	if _, err := os.Stat(filepath.Join(runDir, "progress.json")); err != nil {
		t.Fatalf("the ended run's progress.json is gone, so the check above proves nothing: %v", err)
	}
}

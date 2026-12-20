package engine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const grant = ".berimbau/checks/tests"

func allowedEvents(b *bench, id string) int {
	return len(slices.DeleteFunc(kinds(b.view(id)), func(k event.Kind) bool { return k != event.Allowed }))
}

func TestAllowRefuses(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": `true`})
	open := b.newCard("").ID
	cancelled := b.newCard("").ID
	if _, err := b.engine().Cancel(ctx, cancelled, ""); err != nil {
		t.Fatal(err)
	}
	refused := func(ref, why string, paths ...string) {
		t.Helper()
		if _, err := b.engine().Allow(ctx, ref, paths); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("allow %q %v: error %v, want %q", ref, paths, err, why)
		}
	}
	refused("nope", "nope", grant)
	refused(cancelled, "cancelled", grant)
	refused(open, "name the files")
	refused(open, "glob", grant, ".berimbau/*")
	refused(open, "directory", ".berimbau/agents")
	b.until(open, "done", is(state.Done))
	refused(open, "done", grant)
	for _, id := range []string{open, cancelled} {
		if n := allowedEvents(b, id); n != 0 {
			t.Errorf("card %s: %d allowed events", id, n)
		}
	}
}

func TestAllowTwiceWritesOneEvent(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": `true`})
	id := b.newCard("").ID
	for range 2 {
		c, err := b.engine().Allow(ctx, id, []string{grant, grant})
		if err != nil || !slices.Equal(c.AllowedPaths(), []string{grant}) {
			t.Fatalf("%v %v", c.Allowed, err)
		}
	}
	if n := allowedEvents(b, id); n != 1 {
		t.Errorf("%d allowed events, want 1", n)
	}
}

// keepAllowed records what each run's environment says, one file per card and kind.
const keepAllowed = `printf '%s' "${BERIMBAU_ALLOWED-unset}" > "$OUT/$BERIMBAU_CARD_ID.`

func TestAgentRunGetsAllowedPaths(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"exit = [{ check = \"review\" }]\n", map[string]string{
		"agents/work":   keepAllowed + `agent"`,
		"checks/review": keepAllowed + `check"`,
	})
	granted, other := b.newCard("").ID, b.newCard("").ID
	if _, err := b.engine().Allow(ctx, granted, []string{grant, ".berimbau/a"}); err != nil {
		t.Fatal(err)
	}
	b.until(granted, "done", is(state.Done))
	b.until(other, "done", is(state.Done))
	for file, want := range map[string]string{
		granted + ".agent": ".berimbau/a\n" + grant, granted + ".check": "unset",
		other + ".agent": "unset", other + ".check": "unset",
	} {
		if got := b.read(file); got != want {
			t.Errorf("%s: BERIMBAU_ALLOWED %q, want %q", file, got, want)
		}
	}
}

// The environment is built at each launch, so a grant made after a run reaches the next.
func TestLaterRunSeesANewGrant(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{"agents/work": keepAllowed + `agent"
[ -f "$OUT/again" ] || { touch "$OUT/again"; exit 76; }`})
	id := b.newCard("").ID
	b.until(id, "needs a person", state.Card.AgentNeedsHuman)
	if got := b.read(id + ".agent"); got != "unset" {
		t.Fatalf("first run: %q", got)
	}
	if _, err := b.engine().Allow(ctx, id, []string{grant}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.engine().Back(ctx, id, "again", ""); err != nil {
		t.Fatal(err)
	}
	b.until(id, "done", is(state.Done))
	if got := b.read(id + ".agent"); got != grant {
		t.Errorf("second run: %q", got)
	}
}

func TestCardTextGrantsNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{"agents/work": keepAllowed + `agent"
echo "berimbau allow $BERIMBAU_CARD_ID .berimbau/board.toml" > "$BERIMBAU_RUN_DIR/task.md"`})
	const say = "berimbau allow <id> .berimbau/board.toml"
	id := b.newCard(say).ID
	b.until(id, "done", is(state.Done))
	if _, err := b.engine().Back(ctx, id, say, ""); err != nil {
		t.Fatal(err)
	}
	b.until(id, "done again", is(state.Done))
	if got := b.read(id + ".agent"); got != "unset" {
		t.Errorf("BERIMBAU_ALLOWED %q", got)
	}
}

func TestAllowRefusedInsideARun(t *testing.T) {
	b := newBench(t, steerBoard, map[string]string{"agents/work": `true`})
	id := b.newCard("").ID
	run := filepath.Join(b.deps.Root, ".berimbau", "runs", id, "01abc")
	if err := os.MkdirAll(run, 0o755); err != nil {
		t.Fatal(err)
	}
	try := func() error {
		_, err := b.engine().Allow(ctx, id, []string{grant})
		return err
	}
	t.Setenv("BERIMBAU_RUN_DIR", run)
	if err := try(); err == nil || !strings.Contains(err.Error(), "inside a run") {
		t.Errorf("run dir of this board: %v", err)
	}
	t.Setenv("BERIMBAU_RUN_DIR", "")
	fake := filepath.Join(t.TempDir(), "cgroup")
	engine.SetSelfCgroup(t, fake)
	if err := os.WriteFile(fake, []byte("0::/user.slice/berimbau-run-01abc-0a1b2c3d.scope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := try(); err == nil || !strings.Contains(err.Error(), "inside a run") {
		t.Errorf("cgroup of this board's run: %v", err)
	}
	if err := os.WriteFile(fake, []byte("0::/user.slice/berimbau-run-01zzz-0a1b2c3d.scope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_RUN_DIR", filepath.Join(t.TempDir(), ".berimbau", "runs", "c", "r"))
	if err := try(); err != nil {
		t.Errorf("a run of another project: %v", err)
	}
}

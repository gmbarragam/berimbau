package engine_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

// wsHook is a workspace hook that logs each call to $OUT/hook and keeps each card's
// workspace in $OUT/ws/<card>. FAIL names a verb that fails.
const wsHook = `
echo "$1 $2 $(pwd -P) $BERIMBAU_PROJECT $BERIMBAU_CARD_ID $BERIMBAU_STEP" >> "$OUT/hook"
if [ "$1" = "$FAIL" ]; then echo "stdout before failing"; echo "hook broke: token=hunter2" >&2; exit 1; fi
case $1 in
prepare) mkdir -p "$OUT/ws/$2"; echo "preparing"; echo "$OUT/ws/$2" ;;
release) rm -rf "$OUT/ws/$2" ;;
esac`

const wsBoard = `workspace = ".berimbau/ws"

[[step]]
id = "fix"
agents = [{ name = "work" }]
enter = [{ check = "look" }]
exit = [{ check = "made" }]
`

func wsBench(t *testing.T, fail string) *bench {
	return newBench(t, wsBoard, map[string]string{
		"ws":          "FAIL=" + fail + "\n" + wsHook,
		"agents/work": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done; pwd -P > "$OUT/agent-pwd"; echo "$BERIMBAU_WORKSPACE|$BERIMBAU_PROJECT|$BERIMBAU_RUN_DIR" > "$OUT/agent-env"; touch made-by-agent`,
		"checks/look": `pwd -P > "$OUT/enter-pwd"`,
		"checks/made": `pwd -P > "$OUT/exit-pwd"; test -f made-by-agent`,
	})
}

func real(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWorkspaceHookGivesEachCardItsOwnDirectory(t *testing.T) {
	t.Parallel()
	b := wsBench(t, "")
	c := b.newCard("")
	ws := filepath.Join(b.out, "ws", c.ID)
	recorded := filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace")
	b.until(c.ID, "a running agent", agentRunning)
	if got, err := os.ReadFile(recorded); err != nil || strings.TrimSpace(string(got)) != ws {
		t.Fatalf("recorded workspace %q, %v; want %s", got, err, ws)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "done", is(state.Done))
	root, wsReal := real(t, b.root), real(t, b.out)+"/ws/"+c.ID
	for _, name := range []string{"enter-pwd", "agent-pwd", "exit-pwd"} {
		if got := strings.TrimSpace(b.read(name)); got != wsReal {
			t.Errorf("%s = %q, want the workspace %s", name, got, wsReal)
		}
	}
	env := strings.Split(strings.TrimSpace(b.read("agent-env")), "|")
	if env[0] != ws || env[1] != b.root || !strings.HasPrefix(env[2], filepath.Join(b.root, ".berimbau", "runs", c.ID)+"/") {
		t.Errorf("agent BERIMBAU_WORKSPACE|PROJECT|RUN_DIR = %v; want %s, %s and a run directory in the project", env, ws, b.root)
	}
	if _, err := os.Stat(filepath.Join(b.root, "made-by-agent")); err == nil {
		t.Error("the agent wrote into the project instead of its workspace")
	}
	b.tick()
	calls := strings.Split(strings.TrimSpace(b.read("hook")), "\n")
	want := []string{"prepare " + c.ID + " " + root + " " + b.root + " " + c.ID + " fix", "release " + c.ID + " " + root + " " + b.root + " " + c.ID + " fix"}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("hook calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
	if _, err := os.Stat(ws); err == nil {
		t.Error("release left the workspace")
	}
	if _, err := os.Stat(recorded); err == nil {
		t.Error("the workspace is still recorded after its release")
	}
}

func TestFailingPrepareParksTheCardAndKeepsStderrLocal(t *testing.T) {
	t.Parallel()
	b := wsBench(t, "prepare")
	c := b.newCard("")
	res := b.tick()
	got := b.view(c.ID).Card
	if got.Status != state.AwaitingHuman || got.Reason != engine.ReasonWorkspaceFailed {
		t.Fatalf("card %s (%s), want awaiting_human (workspace_failed)", got.Status, got.Reason)
	}
	if strings.Contains(got.Detail, "hunter2") || !strings.Contains(got.Detail, "exit status 1") ||
		!strings.Contains(got.Detail, filepath.Join(".berimbau", "runs", c.ID, "workspace.log")) {
		t.Errorf("detail %q: want the failure and the log's path, without the stderr", got.Detail)
	}
	if warned := strings.Join(res.Cards[0].Warnings, "\n"); !strings.Contains(warned, "token=hunter2") {
		t.Errorf("tick warnings %q do not show the hook's stderr", warned)
	}
	log, err := os.ReadFile(filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace.log"))
	if err != nil || !strings.Contains(string(log), "stdout before failing") || !strings.Contains(string(log), "token=hunter2") {
		t.Errorf("workspace.log = %q, %v", log, err)
	}
	if b.read("enter-pwd") != "" || b.read("agent-pwd") != "" {
		t.Error("a job ran without its workspace")
	}
	for _, k := range kinds(b.view(c.ID)) {
		if k == event.Claimed {
			t.Error("the card was claimed")
		}
	}
}

func TestFailingReleaseWarnsOnce(t *testing.T) {
	t.Parallel()
	b := wsBench(t, "release")
	c := b.newCard("")
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "done", is(state.Done))
	b.tick()
	b.tick()
	if n := strings.Count(b.read("hook"), "release "); n != 1 {
		t.Fatalf("release ran %d times, want once:\n%s", n, b.read("hook"))
	}
	if _, err := os.Stat(filepath.Join(b.root, ".berimbau", "runs", c.ID, "workspace")); err == nil {
		t.Error("a failed release is still recorded, so it would run again")
	}
}

func TestPrepareMustPrintAnAbsoluteDirectory(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]string{"relative": "echo ws", "missing": `echo "$OUT/nowhere"`, "silent": "true"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, wsBoard, map[string]string{"ws": `[ "$1" = prepare ] && ` + last,
				"agents/work": "true", "checks/look": "true", "checks/made": "true"})
			c := b.newCard("")
			b.tick()
			if got := b.view(c.ID).Card; got.Reason != engine.ReasonWorkspaceFailed {
				t.Fatalf("card %s (%s), want workspace_failed", got.Status, got.Reason)
			}
		})
	}
}

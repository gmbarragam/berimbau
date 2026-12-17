package engine_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
	"berimbau/internal/supervise"
)

// counted starts an agent script: $n is 1 on the first run, 2 on the second, and so on.
const counted = `n=$(( $(cat "$OUT/n" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/n"
`

// keepFeedback leaves what run $n read in OUT/feedback$n.
const keepFeedback = `[ -z "$BERIMBAU_FEEDBACK" ] || cat "$BERIMBAU_FEEDBACK" > "$OUT/feedback$n"
`

// untimedBoard sets no time limit of its own: for runs that no clock is to stop.
const untimedBoard = "[[step]]\nid = \"fix\"\nagents = [{ name = \"work\" }]\n"

// The limit leaves a run that is meant to end by itself time to do so on a loaded machine.
const noteBoard = untimedBoard + "timeout = \"3s\"\n"

func note(run, limit string) string {
	return fmt.Sprintf("The last attempt (run %s) was stopped at its time limit of %s. "+
		"What it changed is still in the work tree, committed or not: "+
		"run git status and git diff first, and continue from there.\n", run, limit)
}

// endedRuns is the ids of the runs a run_ended closed, in order.
func endedRuns(b *bench, card string) []string {
	var out []string
	for _, r := range b.view(card).Records {
		if r.Kind == event.RunEnded {
			out = append(out, *r.Run)
		}
	}
	return out
}

func TestNextAttemptHearsOfTimeout(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{"agents/work": counted + `
[ $n != 1 ] || { echo "half done" > "$BERIMBAU_PROJECT/wip.txt"; exec sleep 30; }
` + keepFeedback + `cat "$BERIMBAU_PROJECT/wip.txt" > "$OUT/wip"`})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if got := outcomes(t, b.view(c.ID)); strings.Join(got, ",") != "timeout,done" {
		t.Fatalf("outcomes %v", got)
	}
	if got, want := b.read("feedback2"), note(endedRuns(b, c.ID)[0], "3s"); got != want {
		t.Errorf("second run's feedback %q, want %q", got, want)
	}
	if got := b.read("wip"); got != "half done\n" {
		t.Errorf("the uncommitted file the timed-out run left holds %q", got)
	}
}

func TestTimeoutNoteKeepsFeedback(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"exit = [{ check = \"review\" }]\n", map[string]string{
		"agents/work": counted + `[ $n != 2 ] || exec sleep 30
` + keepFeedback,
		"checks/review": `[ -f "$OUT/reviewed" ] || { touch "$OUT/reviewed"; echo "fix X"; exit 1; }`,
	})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	want := "fix X\n\n" + note(endedRuns(b, c.ID)[1], "3s")
	if got := b.read("feedback3"); got != want {
		t.Fatalf("third run's feedback %q, want %q", got, want)
	}
}

func TestTimeoutNoteNamesLatestRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"max_attempts = 3\n", map[string]string{
		"agents/work": counted + keepFeedback + `[ $n -ge 3 ] || exec sleep 30`,
	})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if got, want := b.read("feedback3"), note(endedRuns(b, c.ID)[1], "3s"); got != want {
		t.Fatalf("third run's feedback %q, want %q", got, want)
	}
}

func TestNoTimeoutNoteOtherwise(t *testing.T) {
	t.Parallel()
	failOnce := `[ -f "$OUT/reviewed" ] || { touch "$OUT/reviewed"; echo "fix X"; exit 1; }`
	for _, tc := range []struct{ name, first, check, want string }{
		{name: "failed", first: "exit 1"},
		{name: "not_yet", first: "exit 75"},
		{name: "failed check after done", first: "exit 0", check: failOnce, want: "fix X\n"},
		{name: "failed check after needs_human", first: "exit 76", check: failOnce, want: "fix X\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			toml, scripts := untimedBoard, map[string]string{
				"agents/work": counted + keepFeedback + `[ $n != 1 ] || ` + tc.first,
			}
			if tc.check != "" {
				toml, scripts["checks/review"] = toml+"exit = [{ check = \"review\" }]\n", tc.check
			}
			b := newBench(t, toml, scripts)
			c := b.newCard("")
			if tc.first == "exit 76" {
				b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))
				if err := approve(b.deps, c.ID)(); err != nil {
					t.Fatal(err)
				}
			}
			b.until(c.ID, "done", is(state.Done))
			if got := b.read("n"); got != "2\n" {
				t.Fatalf("runs: %q", got)
			}
			if got := b.read("feedback2"); got != tc.want {
				t.Fatalf("second run's feedback %q, want %q", got, tc.want)
			}
		})
	}
	t.Run("another step", func(t *testing.T) {
		t.Parallel()
		b := newBench(t, untimedBoard+"timeout = \"1h\"\nmax_attempts = 1\n\n[[step]]\nid = \"other\"\nagents = [{ name = \"work\" }]\n",
			map[string]string{"agents/work": counted + keepFeedback + `[ $n != 1 ] || { touch "$OUT/up"; exec sleep 30; }`})
		c := b.newCard("")
		b.stopAsOverdue(c.ID)
		c = b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))
		if got := outcomes(t, b.view(c.ID)); strings.Join(got, ",") != "timeout" {
			t.Fatalf("outcomes %v", got)
		}
		if _, err := engine.Open(b.deps).Move(ctx, c.ID, "other", ""); err != nil {
			t.Fatal(err)
		}
		b.take(c.ID)
		b.until(c.ID, "done", is(state.Done))
		if got := b.read("feedback2"); got != "" || b.read("n") != "2\n" {
			t.Fatalf("after %q runs the other step's feedback is %q", b.read("n"), got)
		}
	})
}

func TestTimeoutNoteOtherCheckout(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"enter = [{ check = \"open\" }]\n", map[string]string{
		// The first run shuts the door behind it, so its own checkout launches no second one.
		"agents/work": counted + keepFeedback + `[ $n != 1 ] || { touch "$OUT/shut"; exec sleep 30; }`,
		"checks/open": `[ ! -f "$OUT/shut" ] || exit 75`,
	})
	other := b.checkout()
	c := b.newCard("")
	b.until(c.ID, "timed out", func(c state.Card) bool { return c.LastRun != nil && c.LastRun.Ended != nil && len(c.Open) == 0 })
	if got := outcomes(t, b.view(c.ID)); strings.Join(got, ",") != "timeout" {
		t.Fatalf("outcomes %v", got)
	}
	if err := os.Remove(filepath.Join(b.out, "shut")); err != nil {
		t.Fatal(err)
	}
	b.deps = other
	b.activate(other)
	b.take(c.ID)
	b.until(c.ID, "done", is(state.Done))
	if got := b.read("feedback2"); got != "" || b.read("n") != "2\n" {
		t.Fatalf("after %q runs the other checkout's feedback is %q", b.read("n"), got)
	}
}

// stopAsOverdue waits for the card's agent to make OUT/up, stops it, and rewrites its
// exit as of a stop that came after a limit of 1h: a timeout that no clock has to reach.
func (b *bench) stopAsOverdue(card string) (run string) {
	b.t.Helper()
	run = b.until(card, "running", agentRunning).Active.ID
	b.waitFor("up")
	dir := filepath.Join(b.root, ".berimbau", "runs", card, run)
	p, err := contract.ReadProc(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := supervise.Signal(dir, p); err != nil {
		b.t.Fatal(err)
	}
	exit := filepath.Join(dir, "exit.json")
	eventually(b.t, "exit.json", func() bool { _, err := os.Stat(exit); return err == nil })
	data, err := os.ReadFile(exit)
	if err != nil {
		b.t.Fatal(err)
	}
	var ex map[string]any
	if err := json.Unmarshal(data, &ex); err != nil {
		b.t.Fatal(err)
	}
	if ex["stopped"] != true || ex["timed_out"] == true {
		b.t.Fatalf("setup: exit.json %s", data)
	}
	ex["duration_ms"] = 3_600_001 // as if the stop had come after the deadline
	if data, err = json.Marshal(ex); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(exit, data, 0o644); err != nil {
		b.t.Fatal(err)
	}
	return run
}

// The supervisor stops an overdue run itself. A stop that comes after the deadline, as
// the backstop's, leaves an exit with no timed_out, and counts as a timeout all the same.
func TestBackstopTimeoutIsNoted(t *testing.T) {
	t.Parallel()
	b := newBench(t, untimedBoard+"timeout = \"1h\"\n",
		map[string]string{"agents/work": counted + keepFeedback + `[ $n != 1 ] || { touch "$OUT/up"; exec sleep 30; }`})
	c := b.newCard("")
	run := b.stopAsOverdue(c.ID)
	b.until(c.ID, "done", is(state.Done))
	if got, want := b.read("feedback2"), note(run, "1h"); got != want {
		t.Fatalf("second run's feedback %q, want %q", got, want)
	}
}

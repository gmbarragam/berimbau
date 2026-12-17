package engine_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

func TestExitClassLanded(t *testing.T) {
	for _, tc := range []struct {
		exit contract.Exit
		want contract.Class
	}{
		{contract.Exit{Code: 77}, contract.ClassLanded},
		{contract.Exit{Code: 77, Stopped: true}, contract.ClassStopped},
		{contract.Exit{Code: 77, TimedOut: true}, contract.ClassTimeout},
	} {
		if got := tc.exit.Class(); got != tc.want {
			t.Errorf("%+v.Class() = %s, want %s", tc.exit, got, tc.want)
		}
	}
}

func landedResult(check string, i int) event.CheckRun { return result(check, i, "landed", 77) }

func TestDecideLandedExitCheck(t *testing.T) {
	three := routed
	three.Exit = []board.CheckRef{{Check: "one"}, {Check: "two"}, {Check: "three"}}
	decide(t, []row{{"the second of three", at(exitCard(run(runA, me), 0)).inStep(three).job(exitJob(runA, 1), exited(exitWith(77))),
		engine.Land{Job: exitJob(runA, 1), ForRun: ptr(runA), Result: landedResult("two", 1)}}})
}

func TestDecideLandedEnterCheck(t *testing.T) {
	decide(t, []row{{"before the agent", at(idleCard()).job(enterJob(1, 0), exited(exitWith(77))),
		engine.Land{Job: enterJob(1, 0), Result: landedResult("pr-exists", 0)}}})
}

func TestDecideLandedWhenCheckIsAMiss(t *testing.T) {
	two := routed
	two.Agents = []board.AgentEntry{
		{Name: "fixer-ui", When: []board.CheckRef{{Check: "touches-frontend"}}},
		{Name: "fixer-api", When: []board.CheckRef{{Check: "touches-backend"}}},
	}
	missed := at(idleCard()).inStep(two).job(enterJob(1, 0), exited(exitWith(0))).job(whenJob(1, 0, 0), exited(exitWith(77)))
	decide(t, []row{
		{"the next entry is routed", missed,
			engine.RunCheck{Job: whenJob(1, 1, 0), Check: two.Agents[1].When[0], Timeout: limits.CheckTimeout}},
		{"no entry matched", missed.job(whenJob(1, 1, 0), exited(exitWith(77))),
			engine.Park{Status: state.AwaitingHuman, Reason: engine.ReasonNoAgentMatched,
				Detail: "fixer-ui: touches-frontend exited 77\nfixer-api: touches-backend exited 77"}},
	})
}

// landedDone is the card's one card_done, after checking the card is done and left no job.
func (b *bench) landedDone(card string) (event.CheckRun, string) {
	b.t.Helper()
	v := b.view(card)
	if v.Card.Status != state.Done {
		b.t.Fatalf("card is %s/%s, want done", v.Card.Status, v.Card.Phase)
	}
	var out []event.CardDoneData
	text := ""
	for _, r := range v.Records {
		if r.Kind == event.CardDone {
			var d event.CardDoneData
			if err := json.Unmarshal(r.Data, &d); err != nil {
				b.t.Fatal(err)
			}
			out, text = append(out, d), r.Text["output"]
		}
	}
	if len(out) != 1 || out[0].Landed == nil {
		b.t.Fatalf("card_done events %+v, want one with its landed check", out)
	}
	if slices.Contains(kinds(v), event.Parked) {
		b.t.Fatalf("the card parked: %v", kinds(v))
	}
	if left, _ := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", card, "jobs", "*", "*")); len(left) != 0 {
		b.t.Fatalf("job directories left: %v", left)
	}
	return *out[0].Landed, text
}

func TestAgentExit77Fails(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[defaults]\nmax_attempts = 1\n[[step]]\nid = \"fix\"\nagents = [{ name = \"lands\" }]\n",
		map[string]string{"agents/lands": "exit 77"})
	c := b.until(b.newCard("").ID, "parked", is(state.AwaitingHuman))
	if c.Reason != engine.ReasonAttemptsExhausted || c.Attempts != 1 {
		t.Fatalf("card parked %s after %d attempts, want attempts_exhausted after 1", c.Reason, c.Attempts)
	}
	for _, r := range b.view(c.ID).Records {
		if r.Kind == event.RunEnded && !strings.Contains(string(r.Data), `"outcome":"failed"`) {
			t.Fatalf("run_ended %s, want outcome failed", r.Data)
		}
	}
}

func TestLandedSkipsGate(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"a\"\nexit = [{ check = \"lands\" }, { check = \"later\" }]\ngate = \"human\"\nnext = \"b\"\n"+
		"[[step]]\nid = \"b\"\nagents = [{ name = \"never\" }]\n", map[string]string{
		"checks/lands": "echo delivered; echo second line; echo private >&2; exit 77",
		"checks/later": `echo ran >> "$OUT/later"`,
		"agents/never": `echo ran >> "$OUT/later"`,
	})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	ran, text := b.landedDone(c.ID)
	if ran.Check != "lands" || ran.Outcome != "landed" || ran.Code != 77 || text != "delivered" {
		t.Errorf("landed %+v with output %q", ran, text)
	}
	if got := b.read("later"); got != "" {
		t.Errorf("a later check or agent ran: %q", got)
	}
}

func TestLandedEmptyOutput(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"a\"\nenter = [{ check = \"lands\" }]\nagents = [{ name = \"never\" }]\n",
		map[string]string{"checks/lands": "exit 77", "agents/never": `echo ran >> "$OUT/agent"`})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if _, text := b.landedDone(c.ID); text != "" {
		t.Errorf("output %q, want none", text)
	}
	if got := b.read("agent"); got != "" {
		t.Errorf("the agent ran: %q", got)
	}
}

func TestLandedRecordsOnPausedBoard(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"a\"\nenter = [{ check = \"lands\" }]\nagents = [{ name = \"never\" }]\n",
		map[string]string{"checks/lands": `while [ ! -f "$OUT/go" ]; do sleep 0.05; done; exit 77`, "agents/never": "true"})
	b.deps.Config.InlineWait = 0
	c := b.newCard("")
	b.tick()
	b.deps.Paused = true
	write(t, filepath.Join(b.out, "go"), "")
	b.checkExited(c.ID, 1)
	b.tick()
	b.landedDone(c.ID)
}

func TestLandedSurvivesATickCrash(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"before card_done", "after card_done"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, "[[step]]\nid = \"a\"\nexit = [{ check = \"lands\" }]\n",
				map[string]string{"checks/lands": "echo delivered; exit 77"})
			hit := false
			b.hook = func(p string) {
				if p == point && !hit {
					hit = true
					panic(crash(p))
				}
			}
			c := b.newCard("")
			b.settle(c.ID)
			b.tick()
			if !hit {
				t.Fatalf("never reached %q", point)
			}
			b.landedDone(c.ID)
		})
	}
}

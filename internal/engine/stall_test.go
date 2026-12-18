package engine_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const stallBoard = `
[[step]]
id = "ship"
agents = [{ name = "shipper" }]
exit = [{ check = "synced" }]
max_attempts = 2
`

const tooLong = "Body is too long (maximum is 65536 characters)"

// stalling is a bench whose agent always exits 75 after running script.
func stalling(t *testing.T, script string) *bench {
	t.Helper()
	return newBench(t, stallBoard, map[string]string{
		"agents/shipper": `echo run >> "$OUT/invocations"; ` + script + "\nexit 75",
		"checks/synced":  "exit 0",
	})
}

const saysTooLong = `printf '%s' '{"text":{"summary":"` + tooLong + `\nmore"}}' > "$BERIMBAU_RUN_DIR/meta.json"`

func checkStalled(t *testing.T, b *bench, card, detail string) {
	t.Helper()
	v := b.view(card)
	c := v.Card
	if c.Status != state.AwaitingHuman || c.Reason != engine.ReasonNotYetRepeated || c.Detail != detail || c.Attempts != 0 {
		t.Errorf("status %s, reason %q, detail %q, %d attempts", c.Status, c.Reason, c.Detail, c.Attempts)
	}
	if got := outcomes(t, v); !slices.Equal(got, []string{"not_yet", "not_yet", "not_yet"}) {
		t.Errorf("outcomes %v", got)
	}
}

// The card of the report: a shipper whose PR body is too long said 75 over and over.
func TestRepeatedNotYetParksTheCard(t *testing.T) {
	t.Parallel()
	b := stalling(t, saysTooLong)
	c := b.newCard("")
	for range 25 {
		b.tick()
		b.until(c.ID, "no run in flight", func(c state.Card) bool { return len(c.Open) == 0 })
	}
	checkStalled(t, b, c.ID, tooLong)
	if got := b.read("invocations"); got != "run\nrun\nrun\n" {
		t.Errorf("the agent ran %q", got)
	}
}

// A tick starts an agent run at most once per card after a 75, so three in a row take three ticks.
// Each launch waits for its run's exit.json, so the tick that started the run also sees its 75.
func TestAgentSaying75RunsOncePerTick(t *testing.T) {
	t.Parallel()
	b := stalling(t, "")
	launches := 0
	b.hook = func(p string) {
		if p != "launched" {
			return
		}
		launches++
		eventually(t, "the launched run's exit.json", func() bool {
			exits, _ := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", "*", "*", contract.ExitFile))
			return len(exits) == launches
		})
	}
	c := b.newCard("")
	for tick, want := range []int{1, 2, 3, 3} {
		b.tick()
		if got := strings.Count(b.read("invocations"), "run\n"); got != want {
			t.Errorf("after tick %d the agent ran %d times, want %d", tick+1, got, want)
		}
	}
	if got := b.view(c.ID).Card.Status; got != state.AwaitingHuman {
		t.Errorf("status %s after the fourth tick, want awaiting_human", got)
	}
}

func TestNotYetWithoutASummaryParksWithAReason(t *testing.T) {
	t.Parallel()
	b := stalling(t, "")
	c := b.newCard("")
	b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))
	checkStalled(t, b, c.ID, "3 runs said not_yet and the branch head did not move")
}

func TestNotYetWithANewCommitDoesNotPark(t *testing.T) {
	t.Parallel()
	b := newBench(t, stallBoard, map[string]string{
		"agents/shipper": `set -- n; ` + counter + `; [ $n -gt 4 ] || exit 75`,
		"checks/synced":  "exit 0",
	})
	// The commit lands while the run goes on: after its launch read HEAD, before its end.
	var launches int
	b.hook = func(p string) {
		if p == "launched" {
			if launches++; launches <= 4 {
				b.fake.CommitLocal(stallBoard)
			}
		}
	}
	c := b.newCard("")
	b.until(c.ID, "done", is(state.Done))
	ended := dataOf[event.RunEndedData](t, b.view(c.ID), event.RunEnded)
	if len(ended) != 5 {
		t.Fatalf("run_ended %+v", ended)
	}
	for _, d := range ended[:4] {
		if d.Outcome != "not_yet" || d.SameHead {
			t.Errorf("run_ended %+v, want not_yet without same_head", d)
		}
	}
}

// A HEAD that cannot be read counts as "", so the cap still holds, and the tick says so.
func TestNotYetWithAnUnreadableHeadStillParks(t *testing.T) {
	t.Parallel()
	b := stalling(t, "")
	c := b.newCard("")
	b.fake.Fail("HeadOf", errNoHead)
	var warned bool
	for end := 0; end < 20 && b.view(c.ID).Card.Status != state.AwaitingHuman; end++ {
		for _, ct := range b.tick().Cards {
			warned = warned || len(ct.Warnings) > 0
		}
		b.until(c.ID, "no run in flight", func(c state.Card) bool { return len(c.Open) == 0 })
	}
	checkStalled(t, b, c.ID, "3 runs said not_yet and the branch head did not move")
	if !warned {
		t.Error("no tick warned about HEAD")
	}
}

var errNoHead = errors.New("git is broken")

func TestNotYetStallSurvivesATickCrash(t *testing.T) {
	t.Parallel()
	// "before run_ended" is between exit.json and the run's record.
	for point, runs := range map[string]string{
		"before run_ended": "run\nrun\nrun\n",
		"after claimed":    "run\nrun\nrun\n", // the lost launch never started an agent
	} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			b := stalling(t, saysTooLong)
			var hit atomic.Bool
			b.hook = func(p string) {
				if p == point && hit.CompareAndSwap(false, true) {
					panic(crash(p))
				}
			}
			c := b.newCard("")
			b.settle(c.ID)
			if !hit.Load() {
				t.Fatalf("never reached %q", point)
			}
			checkStalled(t, b, c.ID, tooLong)
			if got := b.read("invocations"); got != runs {
				t.Errorf("the agent ran %q, want %q", got, runs)
			}
		})
	}
}

package engine_test

import (
	"testing"
	"time"

	"berimbau/internal/engine"
)

// A step of the wall clock (an NTP resync, a resume from suspend) is not time the run
// has used: a run inside its timeout is left alone whatever the wall clock reads.

func TestWallClockStepDoesNotStopHealthyRun(t *testing.T) {
	// The run began 1 s ago with a 1 h timeout.
	a := deadline(started(run(runA, me)), now.Add(time.Hour-time.Second))
	for name, step := range map[string]time.Duration{"forward 2h": 2 * time.Hour, "forward 30d": 30 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			x := at(agentCard(a)).at(monoNow).run(runA, alive())
			x.facts.Now = now.Add(step)
			decide(t, []row{{"alive inside its timeout", x, engine.Nothing{}}})
		})
	}
}

func TestWallClockStepBackIsHarmless(t *testing.T) {
	a := deadline(started(run(runA, me)), now.Add(time.Hour-time.Second))
	x := at(agentCard(a)).at(monoNow).run(runA, alive())
	x.facts.Now = now.Add(-2 * time.Hour)
	decide(t, []row{{"alive inside its timeout", x, engine.Nothing{}}})
}

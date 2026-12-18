package engine_test

import (
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
)

// A step of the wall clock (an NTP resync, a resume from suspend) is not time the run
// has used: a run's deadline is judged on the monotonic clock only.

func procWithDeadline(d proc.Instant) contract.Proc {
	p := proc0
	p.DeadlineMono = d
	if d.IsZero() {
		p.TimeoutMs = 0
	}
	return p
}

func aliveWithDeadline(d proc.Instant) engine.RunFacts {
	p := procWithDeadline(d)
	rf := alive()
	rf.Proc = &p
	return rf
}

// healthy is a run 1 s into a 1 h timeout.
func healthy() engine.RunFacts {
	return aliveWithDeadline(monoNow.Add(time.Hour - time.Second))
}

func TestWallClockStepDoesNotStopHealthyRun(t *testing.T) {
	a := deadline(started(run(runA, me)), now.Add(time.Hour-time.Second))
	for name, step := range map[string]time.Duration{"forward 2h": 2 * time.Hour, "forward 30d": 30 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			x := at(agentCard(a)).run(runA, healthy())
			x.facts.Now = now.Add(step)
			decide(t, []row{{"alive inside its timeout", x, engine.Nothing{}}})
		})
	}
}

func TestWallClockStepBackIsHarmless(t *testing.T) {
	a := deadline(started(run(runA, me)), now.Add(time.Hour-time.Second))
	x := at(agentCard(a)).run(runA, healthy())
	x.facts.Now = now.Add(-2 * time.Hour)
	decide(t, []row{{"alive inside its timeout", x, engine.Nothing{}}})
}

func TestRunPastTimeoutIsRecordedAsTimeout(t *testing.T) {
	limit := machine.KillGrace + 60*time.Second
	a := started(run(runA, me))
	farPast := a
	farPast.Started = ptr(*a.Started)
	farPast.Started.Deadline = stamp.Of(now.Add(-24 * time.Hour)) // the wall clock says long overdue
	noMono := aliveWithDeadline(proc.Instant{})
	noMono.Proc.TimeoutMs = 3_600_000 // an old supervisor writes neither; only the mono is missing here
	stop := func(ms *int64) contract.Exit {
		return contract.Exit{Code: 143, Signal: "term", Stopped: true, DurationMs: ms, EndedAt: stamp.Of(now)}
	}
	procOf := func(timeoutMs int64) engine.RunFacts {
		p := proc0
		p.TimeoutMs = timeoutMs
		rf := exited(contract.Exit{})
		rf.Proc = &p
		return rf
	}
	finish := func(name string, ex contract.Exit, rf engine.RunFacts, want string) row {
		rf.Exit = &ex
		return row{name, at(agentCard(a)).run(runA, rf), engine.Finish{Run: a, Outcome: want, Exit: ex}}
	}
	noProc := engine.RunFacts{Exit: ptr(stop(ptr(int64(9_999_999))))}
	noProc.LaunchBy = stamp.Of(now.Add(-time.Minute))
	timedOut := contract.Exit{Code: 143, Signal: "term", TimedOut: true, EndedAt: stamp.Of(now)}
	decide(t, []row{
		{"alive, mono past deadline+grace+backstop", at(agentCard(a)).run(runA, aliveWithDeadline(monoNow.Add(-limit))),
			engine.Backstop{Run: a, Proc: procWithDeadline(monoNow.Add(-limit))}},
		{"alive, mono just before it", at(agentCard(a)).run(runA, aliveWithDeadline(monoNow.Add(-limit+time.Nanosecond))), engine.Nothing{}},
		{"alive, no deadline_mono, wall far past Deadline", at(agentCard(farPast)).run(runA, noMono), engine.Nothing{}},
		{"alive, no timeout", at(agentCard(a)).run(runA, aliveWithDeadline(proc.Instant{})), engine.Nothing{}},
		finish("stopped, duration_ms >= timeout_ms", stop(ptr(int64(3_600_000))), procOf(3_600_000), "timeout"),
		finish("stopped, duration_ms < timeout_ms", stop(ptr(int64(3_599_999))), procOf(3_600_000), "stopped"),
		finish("stopped, no duration_ms", stop(nil), procOf(3_600_000), "stopped"),
		finish("stopped, timeout_ms 0", stop(ptr(int64(9_999_999))), procOf(0), "stopped"),
		finish("timed out", timedOut, procOf(0), "timeout"),
		{"stopped, no proc.json", at(agentCard(a)).run(runA, noProc),
			engine.Finish{Run: a, Outcome: "stopped", Exit: *noProc.Exit}},
	})
}

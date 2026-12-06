package engine_test

import (
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/proc"
)

// The wall clock steps backwards by 8 to 20 s under load on WSL. A launch deadline
// is judged by the monotonic instant, so the wall clock cannot hide a lost launch
// nor revive one that is still starting.

var monoNow = proc.Instant{Boot: "boot-1", Nanos: int64(1000 * time.Hour)}

func mono(rf engine.RunFacts, launchBy proc.Instant) engine.RunFacts {
	rf.LaunchByMono = launchBy
	return rf
}

func (x in) at(m proc.Instant) in { x.facts.Mono = m; return x }

func TestLaunchJudgedByMonotonicInstant(t *testing.T) {
	a := run(runA, me)
	// Wall LaunchBy is far in the future: the wall clock was stepped back after the
	// supervisor's deadline.
	wallFuture := now.Add(time.Hour)
	// Wall LaunchBy is far in the past: the wall clock was stepped forward.
	wallPast := now.Add(-time.Hour)
	decide(t, []row{
		{"mono past though wall reads before LaunchBy + slack",
			at(claimedCard(a)).at(monoNow).run(runA, mono(launchBy(wallFuture), monoNow.Add(-10*time.Second))),
			engine.LoseLaunch{Run: a}},
		{"mono ahead though wall reads past LaunchBy + slack",
			at(claimedCard(a)).at(monoNow).run(runA, mono(launchBy(wallPast), monoNow.Add(20*time.Second))),
			engine.Nothing{}},
		{"near miss: mono inside the slack",
			at(claimedCard(a)).at(monoNow).run(runA, mono(launchBy(wallPast), monoNow.Add(-2*time.Second))),
			engine.Nothing{}},
		{"an instant of an earlier boot is past",
			at(claimedCard(a)).at(monoNow).run(runA, mono(launchBy(wallFuture), proc.Instant{Boot: "boot-0", Nanos: monoNow.Nanos + int64(time.Hour)})),
			engine.LoseLaunch{Run: a}},
		{"a spec.json without launch_by_mono falls back to the wall clock: past",
			at(claimedCard(a)).at(monoNow).run(runA, launchBy(now.Add(-10*time.Second))),
			engine.LoseLaunch{Run: a}},
		{"a spec.json without launch_by_mono falls back to the wall clock: still starting",
			at(claimedCard(a)).at(monoNow).run(runA, launchBy(now.Add(20*time.Second))),
			engine.Nothing{}},
	})
}

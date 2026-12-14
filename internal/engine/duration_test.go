package engine_test

import (
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/state"
)

// TestDurationsSurviveAWallClockStepBack: the wall clock steps back 2 s while the
// agent and its exit check run, so each exit.json ends before its proc.json started.
// The engine's clock steps back too. The run and the check record the supervisor's
// monotonic duration, and an exit.json without one records 0, never a negative.
func TestDurationsSurviveAWallClockStepBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		keep bool // false: an exit.json written before duration_ms existed
	}{{"supervisor's duration", true}, {"no duration in exit.json", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Each script waits for the test before its 0.3 s, so a slow tick cannot see
			// it end, record it and drop its job directory before stepBack reads it.
			// The 0.3 s is the run time the test measures.
			held := func(name string) string {
				return "while [ ! -e \"$OUT/" + name + "\" ]; do sleep 0.01; done\nsleep 0.3"
			}
			b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"nap\" }]\nexit = [{ check = \"slow\" }]\n",
				map[string]string{"agents/nap": held("nap"), "checks/slow": held("slow")})
			clk := idstest.NewFakeClock(time.Now())
			b.deps.Clock = clk
			b.deps.Config.InlineWait = 0 // a check is recorded on a later tick, after the step back
			c := b.newCard("")
			seen := map[string]bool{}

			b.tick() // launches the agent
			write(t, filepath.Join(b.out, "nap"), "")
			runMs := b.stepBack(c.ID, seen, tc.keep)
			clk.Advance(-2 * time.Second)
			b.tick() // records the run, launches the check
			write(t, filepath.Join(b.out, "slow"), "")
			checkMs := b.stepBack(c.ID, seen, tc.keep)
			clk.Advance(-2 * time.Second)
			b.until(c.ID, "done", is(state.Done))

			for what, ms := range map[string]int64{"agent": runMs, "check": checkMs} {
				if ms < 300 {
					t.Fatalf("the supervisor wrote %s duration_ms %d, want >= 300 (it slept 0.3 s)", what, ms)
				}
			}
			wantRun, wantCheck := runMs, checkMs
			if !tc.keep {
				wantRun, wantCheck = 0, 0
			}
			v := b.view(c.ID)
			if runs := dataOf[event.RunEndedData](t, v, event.RunEnded); len(runs) != 1 || runs[0].DurationMs != wantRun {
				t.Errorf("run_ended %+v, want duration_ms %d", runs, wantRun)
			}
			if checks := dataOf[event.CheckResultData](t, v, event.CheckResult); len(checks) != 1 || checks[0].Ms != wantCheck {
				t.Errorf("check_result %+v, want ms %d", checks, wantCheck)
			}
		})
	}
}

// stepBack waits for an exit.json under card's run directories that is not in seen,
// then moves its ended_at to 2 s before its proc.json's started_at, as a wall clock
// stepped back mid-run leaves it. Unless keep, it also drops duration_ms. It returns
// the duration_ms the supervisor wrote.
func (b *bench) stepBack(card string, seen map[string]bool, keep bool) int64 {
	b.t.Helper()
	var dir string
	eventually(b.t, "a new exit.json", func() bool {
		filepath.WalkDir(filepath.Join(b.root, ".berimbau", "runs", card), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == contract.ExitFile && !seen[filepath.Dir(path)] {
				dir = filepath.Dir(path)
			}
			return nil
		})
		return dir != ""
	})
	if dir == "" {
		b.t.FailNow()
	}
	seen[dir] = true
	p, err := contract.ReadProc(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	ex, err := contract.ReadExit(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	if ex.DurationMs == nil {
		b.t.Fatalf("%s/exit.json has no duration_ms", dir)
	}
	ms := *ex.DurationMs
	ex.EndedAt = p.StartedAt.Add(-2 * time.Second)
	if !keep {
		ex.DurationMs = nil
	}
	if err := contract.WriteExit(dir, ex); err != nil {
		b.t.Fatal(err)
	}
	return ms
}

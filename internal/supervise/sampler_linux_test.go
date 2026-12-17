package supervise_test

import (
	"flag"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"berimbau/internal/contract"
)

var cpuCompare = flag.Duration("cpu-compare", 0, "how long TestCPUAgainstSampler runs; 0 skips it")

// The margin was stated before the first run: a run's recorded CPU differs from
// the sampler's by at most 5% of the sampler's figure, or 300 ms if that is more.
const (
	marginShare = 0.05
	marginFloor = 300 * time.Millisecond
)

// TestCPUAgainstSampler runs agents one after another for -cpu-compare and sets
// each recorded CPU time beside what /proc says of the agent's group, read from
// outside the supervisor. Each agent ends with a sleep, so the sampler reads the
// totals after the last child was waited for.
func TestCPUAgainstSampler(t *testing.T) {
	if *cpuCompare <= 0 {
		t.Skip("set -cpu-compare to run it")
	}
	const script = `n=0; while [ $n -lt 40 ]; do dd if=/dev/zero bs=1M count=100 2>/dev/null | sha256sum >/dev/null; n=$((n+1)); done
i=0; while [ $i -lt 2000000 ]; do i=$((i+1)); done
sleep 1`
	var runs, outside int
	var recorded, sampled time.Duration
	var worst float64
	for start := time.Now(); time.Since(start) < *cpuCompare; {
		dir, s := newRun(t, sh(script)...)
		s.Timeout = 10 * time.Minute
		p := launch(t, dir, s)
		var out time.Duration
		var exit contract.Exit
		for {
			if cpu, ok := groupCPU(t, p.PGID()); ok {
				out = cpu
			}
			e, err := contract.ReadExit(dir)
			if err == nil {
				exit = e
				break
			}
			if time.Since(start) > *cpuCompare+10*time.Minute {
				t.Fatal("no exit.json")
			}
			time.Sleep(100 * time.Millisecond)
		}
		if exit.Resources == nil || exit.TimedOut || out == 0 {
			t.Fatalf("run %d: resources %+v, timed out %v, sampled %v", runs, exit.Resources, exit.TimedOut, out)
		}
		in := time.Duration(exit.Resources.UserMs+exit.Resources.SysMs) * time.Millisecond
		diff := (in - out).Abs()
		runs, recorded, sampled = runs+1, recorded+in, sampled+out
		worst = max(worst, float64(diff)/float64(out))
		if diff > max(marginFloor, time.Duration(marginShare*float64(out))) {
			outside++
		}
		t.Logf("run %d: recorded %v, sampled %v", runs, in, out)
	}
	t.Logf("%d runs: recorded %v, sampled %v, worst difference %.2f%%, %d outside the margin",
		runs, recorded, sampled, 100*worst, outside)
	if outside > 0 {
		t.Errorf("%d of %d runs outside the margin", outside, runs)
	}
}

// groupCPU sums user and system time, waited children included, of every
// process in the group. USER_HZ is 100 on Linux.
func groupCPU(t *testing.T, pgid int) (time.Duration, bool) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var ticks int64
	found := false
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		// The fields after the command name start at the state, field 3 of proc(5).
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if len(f) < 15 || f[2] != strconv.Itoa(pgid) {
			continue
		}
		for _, v := range f[11:15] {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			ticks += n
		}
		found = true
	}
	return time.Duration(ticks) * 10 * time.Millisecond, found
}

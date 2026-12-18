package supervise_test

import (
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
)

// TestProcRecordsMonotonicDeadline: the engine judges a run's deadline on the monotonic
// clock, so proc.json carries it, and the timeout, when the spec has one.
func TestProcRecordsMonotonicDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{{"with a timeout", time.Hour}, {"without a timeout", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir, s := newRun(t, sh("true")...)
			s.Timeout = tc.timeout
			before, err := proc.Now()
			if err != nil {
				t.Fatal(err)
			}
			launch(t, dir, s)
			waitExit(t, dir)
			p, err := contract.ReadProc(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.timeout == 0 {
				if !p.DeadlineMono.IsZero() || p.TimeoutMs != 0 {
					t.Fatalf("proc = %+v, want no monotonic deadline", p)
				}
				return
			}
			if p.TimeoutMs != 3_600_000 || p.DeadlineMono.IsZero() || p.DeadlineMono.Boot != before.Boot ||
				p.DeadlineMono.Nanos < before.Nanos+int64(time.Hour) || p.DeadlineMono.Nanos > before.Nanos+int64(time.Hour+time.Minute) {
				t.Fatalf("proc = %+v, want deadline_mono an hour after %+v and timeout_ms 3600000", p, before)
			}
		})
	}
}

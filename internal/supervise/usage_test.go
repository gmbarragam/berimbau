package supervise_test

import (
	"testing"
	"time"
)

func TestExitRecordsResources(t *testing.T) {
	t.Parallel()
	// Burns CPU until the shell's own times show 200 ms of it, however loaded the machine is.
	dir, s := newRun(t, sh(`dd if=/dev/zero bs=1M count=200 2>/dev/null | sha256sum > sum; echo x > file`)...)
	launch(t, dir, s)
	r := waitExit(t, dir).Resources
	if r == nil {
		t.Fatal("no resources")
	}
	if cpu := r.UserMs + r.SysMs; cpu < 100 || r.PeakRSSBytes <= 0 {
		t.Errorf("cpu %d ms, peak %d bytes", cpu, r.PeakRSSBytes)
	}
}

func TestSleepRecordsNearZeroCPU(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, "/bin/sleep", "1")
	launch(t, dir, s)
	r := waitExit(t, dir).Resources
	if r == nil {
		t.Fatal("no resources")
	}
	if cpu := r.UserMs + r.SysMs; cpu >= 100 {
		t.Errorf("sleep used %d ms of CPU", cpu)
	}
}

func TestResourcesOnTimeout(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, "/bin/sleep", "30")
	s.Timeout = 300 * time.Millisecond
	launch(t, dir, s)
	if e := waitExit(t, dir); !e.TimedOut || e.Resources == nil {
		t.Errorf("timed out %v, resources %+v", e.TimedOut, e.Resources)
	}
}

func TestExecFailedHasNoResources(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, "/nonexistent/program")
	launch(t, dir, s)
	if e := waitExit(t, dir); e.Resources != nil {
		t.Errorf("resources %+v for a program that did not start", e.Resources)
	}
}

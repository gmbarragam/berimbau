package supervise

import (
	"os/exec"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
)

// TestDurationCountsFromBeforeTheAgentStarts: a loaded machine can resume the supervisor
// long after the agent began running. That time is part of the run.
func TestDurationCountsFromBeforeTheAgentStarts(t *testing.T) {
	const late = 500 * time.Millisecond
	startCmd = func(c *exec.Cmd) error {
		err := c.Start()
		time.Sleep(late) // the delay is the behaviour under test
		return err
	}
	t.Cleanup(func() { startCmd = (*exec.Cmd).Start })

	mono, err := proc.Now()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := contract.WriteSpec(dir, contract.Spec{
		Argv: []string{"/bin/sh", "-c", "exit 0"}, Dir: dir, LaunchByMono: mono.Add(30 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if code := Main(dir); code != 0 {
		t.Fatalf("Main = %d", code)
	}
	e, err := contract.ReadExit(dir)
	if err != nil || e.DurationMs == nil || *e.DurationMs < late.Milliseconds() {
		t.Fatalf("exit = %+v, %v; want duration_ms >= %d", e, err, late.Milliseconds())
	}
}

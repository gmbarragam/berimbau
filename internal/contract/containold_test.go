package contract_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/contract"
)

// TestOldProcExitSpecStillParse: files written before containment lack its fields.
func TestOldProcExitSpecStillParse(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		contract.SpecFile: `{"argv":["x"],"dir":"/","env":[],"timeout_ns":0,"grace_ns":0,"launch_by":"2026-01-01T00:00:00Z","stdout":"","stderr":""}`,
		contract.ProcFile: `{"supervisor":{"pid":1,"start":"a"},"agent":{"pid":2,"start":"b"},"started_at":"2026-01-01T00:00:00Z","deadline":"2026-01-01T00:00:00Z"}`,
		contract.ExitFile: `{"code":0,"signal":"","err":"","timed_out":false,"stopped":false,"killed":false,"ended_at":"2026-01-01T00:00:00Z"}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := contract.ReadSpec(dir)
	if err != nil || s.Contain != (contract.Contain{}) {
		t.Errorf("spec = %+v, %v", s, err)
	}
	p, err := contract.ReadProc(dir)
	if err != nil || p.Cgroup != "" || p.ContainOff != "" {
		t.Errorf("proc = %+v, %v", p, err)
	}
	e, err := contract.ReadExit(dir)
	if err != nil || e.Reaped != 0 || e.TaskLimit != 0 {
		t.Errorf("exit = %+v, %v", e, err)
	}
}

package contract_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/contract"
)

// TestProcReadsWithoutDeadlineMono: a proc.json from a supervisor of an older binary
// has neither monotonic field.
func TestProcReadsWithoutDeadlineMono(t *testing.T) {
	dir := t.TempDir()
	body := `{"supervisor":{"pid":1,"start":"a"},"agent":{"pid":2,"start":"b"},"started_at":"2026-01-01T00:00:00Z","deadline":"2026-01-01T01:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, contract.ProcFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := contract.ReadProc(dir)
	if err != nil || !p.DeadlineMono.IsZero() || p.TimeoutMs != 0 || p.Deadline.IsZero() {
		t.Errorf("proc = %+v, %v", p, err)
	}
}

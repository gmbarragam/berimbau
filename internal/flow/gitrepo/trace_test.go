package gitrepo_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/flow/gitrepo"
	"berimbau/internal/spantrace"
)

// A git call is one span with its exit code and nothing of the repository.
func TestGitSpanExit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trace")
	t.Setenv("BERIMBAU_TRACE", dir)
	spantrace.Reset()
	t.Cleanup(spantrace.Reset)

	notARepo := t.TempDir()
	if _, err := gitrepo.New(notARepo).Local(context.Background()); err == nil {
		t.Log("Local succeeded outside a repository; the span is still checked")
	}
	spantrace.Flush()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("trace files = %v", files)
	}
	b, _ := os.ReadFile(files[0])
	if !strings.Contains(string(b), `"name":"git"`) {
		t.Fatalf("no git span:\n%s", b)
	}
	if !strings.Contains(string(b), `"exit":128`) && !strings.Contains(string(b), `"exit":1}`) {
		t.Errorf("a failing git call has no non-zero exit:\n%s", b)
	}
	if strings.Contains(string(b), notARepo) {
		t.Errorf("the trace holds the repository path:\n%s", b)
	}
}

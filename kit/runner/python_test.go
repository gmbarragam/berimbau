package runner_test

import (
	"os/exec"
	"testing"
)

// TestPythonUnitTests runs test_runner.py, the runner's own unit tests, so the gate
// that runs `go test ./...` (the tests check and CI) covers them. Before this, nothing
// ran them, and a card's new tests could land never having passed once.
func TestPythonUnitTests(t *testing.T) {
	for _, tool := range []string{"python3", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("kit tests need %s: %v", tool, err)
		}
	}
	cmd := exec.Command("python3", "-I", "-m", "unittest", "discover", "-s", ".", "-p", "test_runner.py")
	cmd.Dir = "."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3 -m unittest test_runner.py: %v\n%s", err, out)
	}
}

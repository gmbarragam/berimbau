package cli_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// TestTraceWatchHelper is a `tick --watch --forever` in a process of its own.
func TestTraceWatchHelper(t *testing.T) {
	dir := os.Getenv("CLI_TEST_TRACE_DIR")
	if dir == "" {
		t.Skip("a helper of another test")
	}
	t.Setenv("BERIMBAU_TRACE", dir)
	t.Setenv("BERIMBAU_CONFIG", os.Getenv("CLI_TEST_CONFIG"))
	args := []string{"tick", "--watch", "--forever", "--interval", "1s"}
	cli.Main(args, strings.NewReader(""), io.Discard, io.Discard, gitrepo.New)
}

func TestTraceSigtermLeavesWholeLines(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	dir := filepath.Join(t.TempDir(), "trace")
	c := exec.Command(os.Args[0], "-test.run=^TestTraceWatchHelper$")
	c.Env = append(os.Environ(), "CLI_TEST_TRACE_DIR="+dir, "CLI_TEST_CONFIG="+filepath.Join(p.root, "config.toml"))
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		paths, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		if len(paths) == 1 {
			if b, _ := os.ReadFile(paths[0]); strings.Contains(string(b), `"sleep"`) {
				break
			}
		}
		if time.Now().After(end) {
			c.Process.Kill()
			c.Wait()
			t.Fatal("the watch wrote no sleep span")
		}
	}
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err != nil {
		t.Fatalf("the watch did not end cleanly: %v", err)
	}
	// traceFiles parses every line and requires each file to end in a newline.
	var spans []span
	for _, f := range traceFiles(t, dir) {
		spans = append(spans, f...)
	}
	// The command span ends last: it is there when the signal ended the watch in order.
	if len(byName(spans, "command")) != 1 {
		t.Errorf("no command span after SIGTERM: %+v", spans)
	}
}

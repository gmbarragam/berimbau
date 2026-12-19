package spantrace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestKillHelper records spans until it is killed.
func TestKillHelper(t *testing.T) {
	dir := os.Getenv("SPANTRACE_KILL_DIR")
	if dir == "" {
		t.Skip("a helper of another test")
	}
	t.Setenv("BERIMBAU_TRACE", dir)
	Reset()
	spanCap = 1 << 30
	// Bounded, so a helper whose parent died does not run on.
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		_, s := Start(context.Background(), Command)
		s.End()
		time.Sleep(time.Microsecond)
	}
}

func TestWholeLinesOnKill(t *testing.T) {
	for round := 0; round < 5; round++ {
		dir := filepath.Join(t.TempDir(), "trace")
		c := exec.Command(os.Args[0], "-test.run=^TestKillHelper$")
		c.Env = append(os.Environ(), "SPANTRACE_KILL_DIR="+dir)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(time.Millisecond) {
			if fs := files(t, dir); len(fs) == 1 {
				if fi, err := os.Stat(fs[0]); err == nil && fi.Size() > 16<<10 {
					break
				}
			}
			if time.Now().After(end) {
				c.Process.Kill()
				c.Wait()
				t.Fatal("the helper wrote no spans")
			}
		}
		if err := c.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		c.Wait() // ends by the signal
		b, err := os.ReadFile(files(t, dir)[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(string(b), "\n") {
			t.Fatalf("round %d: the file ends mid-line", round)
		}
		for _, l := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
			var x line
			if err := json.Unmarshal([]byte(l), &x); err != nil {
				t.Fatalf("round %d: line %q: %v", round, l, err)
			}
		}
	}
}

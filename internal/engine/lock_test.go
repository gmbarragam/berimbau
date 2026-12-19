package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"berimbau/internal/spantrace"
)

// traced records spans of fn into a fresh directory and returns them in file order.
func traced(t *testing.T, fn func()) []struct {
	Name string `json:"name"`
	ID   uint64 `json:"id"`
} {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("BERIMBAU_TRACE", dir)
	spantrace.Reset()
	t.Cleanup(spantrace.Reset)
	fn()
	spantrace.Flush()
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("trace files = %v", files)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var out []struct {
		Name string `json:"name"`
		ID   uint64 `json:"id"`
	}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var s struct {
			Name string `json:"name"`
			ID   uint64 `json:"id"`
		}
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestLockSpans(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".lock")
	spans := traced(t, func() {
		unlock, err := lock(context.Background(), projectLock, path, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Held: a second lock is refused, its wait span ends and no held span follows.
		if _, err := lock(context.Background(), projectLock, path, 0); !errors.Is(err, errLockHeld) {
			t.Fatalf("second lock: %v, want errLockHeld", err)
		}
		unlock()
	})
	var names []string
	for _, s := range spans {
		names = append(names, s.Name)
	}
	// Spans are written as they end: wait, the refused wait, then held at unlock.
	want := []string{"lock.wait.project", "lock.wait.project", "lock.held.project"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("spans = %v, want %v", names, want)
	}
}

func TestActNameCoversEveryAction(t *testing.T) {
	for _, a := range []Action{DropJob{}, CloseOrphan{}, Adopt{}, LoseLaunch{}, Finish{}, Interrupt{}, Backstop{},
		RunCheck{}, PrepareWorkspace{}, ReleaseWorkspace{}, WaitCheck{}, RecordCheck{}, Advance{}, Done{}, Land{}, Park{}, Launch{}} {
		if n := actName(a); !slices.Contains(spantrace.Names, n) {
			t.Errorf("%T maps to %q, which is not in Names", a, n)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown Action did not panic")
		}
	}()
	actName(struct{ Action }{})
}

// A child forked while the lock is held keeps a copy of its fd until it execs.
// Releasing must not depend on every copy being closed.
func TestReleaseFreesTheLockWhileAChildHoldsACopyOfItsFD(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the fd through /proc")
	}
	path := filepath.Join(t.TempDir(), ".lock")
	release, err := lock(context.Background(), projectLock, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	copyOfFD := openFDOf(t, path)
	child := exec.Command("/bin/sleep", "30")
	child.ExtraFiles = []*os.File{copyOfFD}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	copyOfFD.Close()

	release()
	again, err := lock(context.Background(), projectLock, path, 0)
	if err != nil {
		t.Fatalf("lock after release, with a child still holding a copy: %v", err)
	}
	again()
}

func openFDOf(t *testing.T, path string) *os.File {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.HasSuffix(target, path) {
			fd, _ := strconv.Atoi(e.Name())
			dup, err := syscall.Dup(fd)
			if err != nil {
				t.Fatal(err)
			}
			return os.NewFile(uintptr(dup), path)
		}
	}
	t.Fatalf("no open fd for %s", path)
	return nil
}

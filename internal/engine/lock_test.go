package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A child forked while the lock is held keeps a copy of its fd until it execs.
// Releasing must not depend on every copy being closed.
func TestReleaseFreesTheLockWhileAChildHoldsACopyOfItsFD(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("finds the fd through /proc")
	}
	path := filepath.Join(t.TempDir(), ".lock")
	release, err := lock(path, 0)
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
	again, err := lock(path, 0)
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

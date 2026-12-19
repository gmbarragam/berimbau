package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A package that never uses the state directory must leave nothing behind, and one that
// does removes it with RemoveState.
func TestStateDirectoryIsNotLeftBehind(t *testing.T) {
	dir := os.Getenv("XDG_STATE_HOME")
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("%s before any use: %v, want it not to exist", dir, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	RemoveState()
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("%s after RemoveState: %v, want it gone", dir, err)
	}
}

func TestStateHomeIsHermetic(t *testing.T) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		t.Fatal("XDG_STATE_HOME is not set")
	}
	if !strings.HasPrefix(dir, os.TempDir()) {
		t.Fatalf("XDG_STATE_HOME %q is not under the temp dir %q", dir, os.TempDir())
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(dir, filepath.Join(home, ".local")) {
		t.Fatalf("XDG_STATE_HOME %q is under the real state dir", dir)
	}
}

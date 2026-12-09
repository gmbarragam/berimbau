package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

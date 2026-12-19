package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testTmp runs scripts/test-tmp with TMPDIR set to tmpdir and returns the directory it prints.
func testTmp(t *testing.T, tmpdir, memory string) string {
	t.Helper()
	cmd := exec.Command("./test-tmp", memory)
	cmd.Env = append(os.Environ(), "TMPDIR="+tmpdir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("test-tmp: %v\n%s", err, out)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestTestTmpKeepsACallersChoice(t *testing.T) {
	if got := testTmp(t, "/elsewhere", t.TempDir()); got != "/elsewhere" {
		t.Errorf("printed %q, want the TMPDIR already set", got)
	}
}

func TestTestTmpFallsBackWithoutMemory(t *testing.T) {
	if got := testTmp(t, "", filepath.Join(t.TempDir(), "missing")); got != "/tmp" {
		t.Errorf("printed %q, want /tmp", got)
	}
}

func TestTestTmpRefusesALink(t *testing.T) {
	memory, target := t.TempDir(), t.TempDir()
	dir := testTmp(t, "", memory)
	if dir == "/tmp" {
		t.Skip("less than 2 GB free")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	if got := testTmp(t, "", memory); got != "/tmp" {
		t.Errorf("printed %q for a link, want /tmp", got)
	}
}

// Go's test cache records TMPDIR, so the path must not change from run to run.
func TestTestTmpIsStableAndDropsOnlyOldLeftovers(t *testing.T) {
	memory := t.TempDir()
	dir := testTmp(t, "", memory)
	if dir == "/tmp" {
		t.Skip("less than 2 GB free")
	}
	old, running := filepath.Join(dir, "old"), filepath.Join(dir, "running")
	for _, d := range []string{old, running} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if again := testTmp(t, "", memory); again != dir {
		t.Errorf("printed %q, then %q", dir, again)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the five-hour-old directory: %v, want it gone", err)
	}
	if _, err := os.Stat(running); err != nil {
		t.Errorf("the new directory: %v, want it kept", err)
	}
}

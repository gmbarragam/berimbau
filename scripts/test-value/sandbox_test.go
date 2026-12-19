package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Seen 2026-12-09: a systemd mutant ran with the real HOME and rewrote the person's
// ~/.config/systemd/user/berimbau.service. Every run the tool starts gets its own HOME
// and XDG dirs.
func TestRunsNeverReachTheRealHome(t *testing.T) {
	skipShort(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if code, out, errOut := runTool(t, "./testdata/homewriter"); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "test-value-marker")); err == nil {
		t.Fatal("a run wrote into the caller's HOME")
	}
}

// A test that writes into the package directory stops the run: the next mutant could
// write anywhere the package's code can.
func TestALeakIntoTheCheckoutStopsTheRun(t *testing.T) {
	skipShort(t)
	leaked := filepath.Join("testdata", "leaker", "leaked-by-test")
	t.Cleanup(func() { os.Remove(leaked) })
	code, _, errOut := runTool(t, "./testdata/leaker")
	if code == 0 {
		t.Fatal("exit 0, want the run stopped")
	}
	if !strings.Contains(errOut, "leaked-by-test") {
		t.Errorf("stderr does not name the leaked file:\n%s", errOut)
	}
}

func TestSandboxEnvMovesHomeAndKeepsGoCaches(t *testing.T) {
	env := sandboxEnv([]string{"HOME=/real", "XDG_CONFIG_HOME=/real/.config", "GOCACHE=/old", "TMPDIR=/real/tmp", "GOTMPDIR=/real/tmp", "PATH=/bin"}, "/sb", []string{"GOCACHE=/cache"})
	got := strings.Join(env, " ")
	for _, want := range []string{"HOME=/sb", "TMPDIR=/sb/tmp", "XDG_CONFIG_HOME=/sb/.config", "XDG_STATE_HOME=/sb/.local/state", "GOCACHE=/cache", "PATH=/bin"} {
		if !strings.Contains(got, want) {
			t.Errorf("env %q lacks %s", got, want)
		}
	}
	for _, bad := range []string{"/real", "GOCACHE=/old"} {
		if strings.Contains(got, bad) {
			t.Errorf("env %q keeps %s", got, bad)
		}
	}
}

package systemd_test

import (
	"os"
	"testing"

	_ "berimbau/internal/testenv"
)

// pkgDir is the package's directory, for a test that reads the source tree.
var pkgDir string

// TestMain runs the package's tests in a temp directory and with a temp HOME, so a
// unit path computed wrong (empty, relative, or past XDG_CONFIG_HOME) lands there and
// never in the checkout or the person's real user units. Seen 2026-12-09: a mutant
// rewrote the real ~/.config/systemd/user/berimbau.service.
func TestMain(m *testing.M) {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	pkgDir = wd
	dir, err := os.MkdirTemp("", "systemd-test-")
	if err != nil {
		panic(err)
	}
	if err := os.Chdir(dir); err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

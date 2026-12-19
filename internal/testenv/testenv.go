// Package testenv makes the tests hermetic to the caller's BERIMBAU_* variables, so
// go test ./... gives the same result in a person's shell, inside a berimbau agent and
// inside a check.
//
// The rule: a test sees no BERIMBAU_* variable it did not set. Every directory with
// tests blank-imports this package from a file testenv_test.go, and its init removes
// the inherited variables before any test or TestMain runs. A test that needs one sets
// it itself. TestEveryTestDirectoryImportsTestenv enforces the file.
//
// A helper process that a test binary re-executes (a supervisor, a launcher) keeps what
// its parent set on purpose: the marker variable holds the path of the binary that has
// already removed the inherited ones.
package testenv

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
)

const (
	prefix = "BERIMBAU_"
	marker = prefix + "TEST_HERMETIC"
)

// state is the state directory this process chose; "" in a helper it re-executes.
var state string

// RemoveState deletes the state directory, if a test made it. A TestMain of a package
// whose tests do calls it after m.Run.
func RemoveState() {
	if state != "" {
		os.RemoveAll(state)
	}
}

func init() {
	exe, err := os.Executable()
	if err != nil {
		panic("testenv: " + err.Error())
	}
	if os.Getenv(marker) == exe {
		return
	}
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, prefix) {
			if err := os.Unsetenv(name); err != nil {
				panic("testenv: " + err.Error())
			}
		}
	}
	// The state directory (launch.lock, wake) is a fresh one, so no test touches the real one.
	// It is only named here: most packages never write to it, and nothing would remove it.
	state = filepath.Join(os.TempDir(), "berimbau-state-"+rand.Text())
	if err := os.Setenv("XDG_STATE_HOME", state); err != nil {
		panic("testenv: " + err.Error())
	}
	if err := os.Setenv(marker, exe); err != nil {
		panic("testenv: " + err.Error())
	}
}

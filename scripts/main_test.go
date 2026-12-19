package scripts

import (
	"os"
	"testing"

	"berimbau/internal/testenv"
)

// sharedDirs holds the directories more than one test reads, so no test's own cleanup may
// delete them.
var sharedDirs []string

func TestMain(m *testing.M) {
	code := m.Run()
	for _, dir := range sharedDirs {
		os.RemoveAll(dir)
	}
	testenv.RemoveState()
	os.Exit(code)
}

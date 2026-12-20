package engine

import "testing"

// SetSelfCgroup points the inside-a-run check at a file of the test's own.
func SetSelfCgroup(t *testing.T, path string) {
	old := selfCgroup
	selfCgroup = path
	t.Cleanup(func() { selfCgroup = old })
}

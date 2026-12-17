package engine_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/state"
)

// holding is the files under dir whose content holds marker.
func holding(t *testing.T, dir, marker string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), marker) {
			names = append(names, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// What an agent prints, and its transcript, can hold an account email or home paths,
// so they never reach the store, however the run ends.
func TestAgentOutputStaysLocal(t *testing.T) {
	t.Parallel()
	const stdout, stderr, transcript = "marker-on-stdout", "marker-on-stderr", "marker-in-transcript"
	for _, tc := range []struct {
		name, exit string
		want       state.Status
	}{
		{"done", "0", state.Done},
		{"attempts exhausted", "1", state.AwaitingHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"chatty\" }]\nmax_attempts = 2\n",
				map[string]string{"agents/chatty": "echo " + stdout + "\necho " + stderr + " >&2\n" +
					"echo " + transcript + ` > "$BERIMBAU_RUN_DIR/transcript.jsonl"` + "\nexit " + tc.exit})
			b.until(b.newCard("").ID, string(tc.want), is(tc.want))
			for _, marker := range []string{stdout, stderr, transcript} {
				if got := holding(t, b.files.Root, marker); len(got) != 0 {
					t.Errorf("%s reached the store: %v", marker, got)
				}
				if len(holding(t, filepath.Join(b.root, ".berimbau", "runs"), marker)) == 0 {
					t.Errorf("%s is in no run directory: the agent did not leave it", marker)
				}
			}
			if len(holding(t, b.files.Root, "run_ended")) == 0 {
				t.Fatal("the store holds no run_ended: the search sees no page")
			}
		})
	}
}

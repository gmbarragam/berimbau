package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two cards taken on one flow continue on the next after update --yes, with no take:
// the tick runs the new exit check on both (issue #43).
func TestUpdateMovesOpenCards(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	root, out := t.TempDir(), t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	c := &cli{t: t, bin: build(t), dir: root, configPath: cfg}
	git := func(script string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = root
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v\n%s", err, out)
		}
	}
	show := func(args ...string) string {
		t.Helper()
		stdout, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, stdout, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), stdout)
		return stdout
	}
	// The check records which version of itself ran for which card.
	// Each version differs in length from the one before: git can miss a same-size
	// rewrite when the wall clock steps back and the file's times repeat.
	check := func(version string) {
		t.Helper()
		path := filepath.Join(root, ".berimbau", "checks", "tests")
		write(t, path, "#!/bin/sh\necho "+version+" >> '"+out+"'/\"$BERIMBAU_CARD_ID\"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	git("git init -q -b main")
	write(t, cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\n")
	write(t, filepath.Join(root, ".gitignore"), ".berimbau/runs/\n.berimbau/store/\n")
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"verify\"\nexit = [{ check = \"tests\" }]\n")
	check("old")
	git("git add .berimbau .gitignore && git commit -qm board")
	show("update", "--yes")
	ids := []string{
		strings.Fields(show("add", "one"))[0],
		strings.Fields(show("add", "two"))[0],
	}
	check("second")
	git("git commit -qam check")

	var rep struct {
		Moved, Pinned []string
		Why           map[string]string
	}
	if err := json.Unmarshal([]byte(show("update", "--yes", "--json")), &rep); err != nil {
		t.Fatal(err)
	}
	moved := slices.Clone(rep.Moved)
	slices.Sort(moved)
	want := slices.Clone(ids)
	slices.Sort(want)
	if !slices.Equal(moved, want) || len(rep.Pinned) != 0 || len(rep.Why) != 0 {
		t.Errorf("update moved %v, pinned %v (%v); want both of %v moved", rep.Moved, rep.Pinned, rep.Why, ids)
	}
	if ticked := show("tick"); strings.Contains(ticked, "flow_changed") {
		t.Fatalf("a card is held after the update:\n%s", ticked)
	}
	for _, id := range ids {
		// Let the card finish, so no check outlives the test.
		view := show("card", id)
		for end := time.Now().Add(30 * time.Second); !strings.Contains(view, "card_done"); view = show("card", id) {
			if time.Now().After(end) || strings.Contains(view, "flow_changed") {
				t.Fatalf("card %s never reached done:\n%s", id, view)
			}
			time.Sleep(100 * time.Millisecond)
			show("tick")
		}
		if ran, err := os.ReadFile(filepath.Join(out, id)); err != nil || string(ran) != "second\n" {
			t.Errorf("card %s ran check %q (%v), want the new one", id, ran, err)
		}
	}

	// The text output says which card moved, and why another did not.
	moving := strings.Fields(show("add", "three"))[0]
	stopped := strings.Fields(show("add", "four"))[0]
	show("stop", stopped)
	check("third")
	git("git commit -qam third")
	text := show("update", "--yes")
	if !strings.Contains(text, "card "+moving+" continues on flow ") ||
		!strings.Contains(text, "card "+stopped+" stays on its flow: it is stopped") {
		t.Errorf("update:\n%s", text)
	}

	// A stopped card whose step the next flow drops is told both.
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"other\"\nexit = [{ check = \"tests\" }]\n")
	git("git commit -qam rename")
	text = show("update", "--yes")
	if !strings.Contains(text, "card "+stopped+" stays on its flow: it is stopped") ||
		!strings.Contains(text, "; also step verify is not on flow ") {
		t.Errorf("update:\n%s", text)
	}
	// What the flow leaves behind is listed before the flow is made active.
	would := strings.Index(text, "card "+stopped+" would stay on its flow: step verify is not on flow ")
	if active := strings.Index(text, " is active ("); would < 0 || active < 0 || would > active {
		t.Errorf("update lists the cards left behind at %d, the flow is active at %d:\n%s", would, active, text)
	}
}

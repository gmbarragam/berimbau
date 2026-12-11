package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestTwoCardsSaying75TakeTurns: the built binary, two cards whose enter check records
// its card and says 75, and four ticks, one check running in each. The cards alternate,
// by the ended_mono each check's exit.json carries. `go test -v` prints the session.
func TestTwoCardsSaying75TakeTurns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config+"inline_wait = \"0s\"\n")
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"),
		"[[step]]\nid = \"pr\"\nenter = [{ check = \"ci\" }]\nagents = [{ name = \"never\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	for name, body := range map[string]string{
		"agents/never": "exit 0",
		// It stays running until the test releases it, so its tick cannot see the 75 and give
		// the room to the other card as well. It gives up after about 20 s.
		"checks/ci": `echo "$BERIMBAU_CARD_ID" >> "$BERIMBAU_PROJECT/ran"
n=0
while [ ! -f "$BERIMBAU_PROJECT/release" ] && [ $n -lt 2000 ]; do sleep 0.01; n=$((n+1)); done
rm -f "$BERIMBAU_PROJECT/release"
exit 75`,
	} {
		path := filepath.Join(root, ".berimbau", name)
		write(t, path, "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}
	show := func(args ...string) string {
		t.Helper()
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), out)
		return out
	}
	show("update", "--yes")
	a := strings.Fields(show("new", "A", "--take"))[0]
	b := strings.Fields(show("new", "B", "--take"))[0]
	// Ids made in the same millisecond are not ordered by creation, and the tick serves the
	// lowest id first: name the cards by that order, not by the order they were made in.
	if b < a {
		a, b = b, a
	}

	var exitJSON string
	for _, id := range []string{a, b, a, b} {
		show("tick")
		write(t, filepath.Join(root, "release"), "")
		pattern := filepath.Join(root, ".berimbau", "runs", id, "jobs", "*", "*", "exit.json")
		var exits []string
		for end := time.Now().Add(20 * time.Second); len(exits) != 1; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no exit.json for %s", id)
			}
			exits, _ = filepath.Glob(pattern)
		}
		data, err := os.ReadFile(exits[0])
		if err != nil {
			t.Fatal(err)
		}
		exitJSON = string(data)
	}
	ran, err := os.ReadFile(filepath.Join(root, "ran"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("checks ran for:\n%slast exit.json:\n%s", ran, exitJSON)
	if want := strings.Join([]string{a, b, a, b}, "\n") + "\n"; string(ran) != want {
		t.Fatalf("the checks ran for %q, want %q", ran, want)
	}
	if !strings.Contains(exitJSON, `"ended_mono"`) {
		t.Fatalf("exit.json has no ended_mono: %s", exitJSON)
	}
}

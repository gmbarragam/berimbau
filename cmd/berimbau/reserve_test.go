package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHeavyCardReservesRoom: the built binary at wip 3, with light cards around a
// weight-3 card, shows the reservation in status and then launches the heavy card ahead
// of a newer light one. `go test -v` prints the session.
func TestHeavyCardReservesRoom(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config+"wip = 3\nreserve_after = \"2s\"\n")
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "workspace = \".berimbau/ws\"\n"+
		"[[step]]\nid = \"light\"\nagents = [{ name = \"wait\" }]\n"+
		"[[step]]\nid = \"heavy\"\nweight = 3\nagents = [{ name = \"wait\" }]\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	for name, body := range map[string]string{
		"agents/wait": `while [ ! -f "$BERIMBAU_PROJECT/go" ] && [ ! -f "$BERIMBAU_PROJECT/go-$BERIMBAU_CARD_ID" ]; do sleep 0.05; done`,
		"ws":          `[ "$1" != prepare ] || { mkdir -p "$BERIMBAU_PROJECT/trees/$2" && echo "$BERIMBAU_PROJECT/trees/$2"; }`,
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
	newCard := func(title string) string { return strings.Fields(show("new", title, "--take"))[0] }
	status := func(id string) string {
		t.Helper()
		var v card
		c.ok(&v, "card", id)
		return v.Status
	}
	release := func(name string) { write(t, filepath.Join(root, name), "") }
	// tickUntil ticks quietly until the card has the status.
	tickUntil := func(id, want string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); status(id) != want; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("card %s is %s, want %s", id, status(id), want)
			}
			c.ok(&struct{}{}, "tick")
		}
	}
	var all []string
	t.Cleanup(func() {
		release("go")
		for _, id := range all {
			tickUntil(id, "done")
		}
	})

	show("update", "--yes")
	first := newCard("light one")
	show("tick")
	heavy := newCard("heavy")
	show("move", heavy, "heavy")
	second := newCard("light two")
	all = []string{first, heavy, second}
	show("tick")
	if out := show("status"); strings.Contains(out, "waiting for room") {
		t.Fatal("reserved before reserve_after")
	}

	time.Sleep(2100 * time.Millisecond)
	release("go-" + first)
	tickUntil(first, "done")
	third := newCard("light three")
	all = append(all, third)
	show("tick")
	if out := show("status"); !strings.Contains(out, "waiting for room (reserved since ") || status(third) != "idle" {
		t.Fatalf("the heavy card does not reserve; light three is %s", status(third))
	}
	if out := show("status", "--json"); strings.Count(out, `"reserved_since"`) != 1 {
		t.Fatal("status --json does not mark one card")
	}

	release("go-" + second)
	tickUntil(second, "done")
	show("tick")
	show("status")
	if status(heavy) != "running" || status(third) != "idle" {
		t.Fatalf("heavy is %s and light three %s, want running and idle", status(heavy), status(third))
	}
}

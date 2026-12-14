package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// With no config.toml, init --runner none writes one with auto_take off; once the person
// turns it on and adds their identity, a card nobody took is taken and run by the next
// ticks.
func TestInitConfigAutoTakesACard(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	root := t.TempDir()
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
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), out)
		return out
	}

	git("git init -q -b main")
	show("init", "--runner", "none")
	written, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("$ cat config.toml\n%s", written)
	// init wrote a local: identity or left the commented line, as this machine's gh has it.
	mine := regexp.MustCompile(`(?m)^(# )?identity = .*\n`).ReplaceAllString(string(written), "")
	on := strings.Replace(mine, "\nauto_take = false\n", "\nauto_take = true\n", 1)
	if on == mine {
		t.Fatalf("no auto_take = false line to turn on:\n%s", written)
	}
	write(t, cfg, on+"identity = \"github:ana\"\nmachine = \"laptop\"\n")
	git("git add .berimbau .gitignore && git commit -qm board")
	show("update", "--yes")
	id := strings.Fields(show("add", "--no-take", "hello"))[0]
	first := show("tick")
	if !strings.Contains(first, "auto-take: took card "+id+` "hello"`) || !strings.Contains(first, "(shown once)") {
		t.Errorf("the first tick did not announce the take:\n%s", first)
	}
	if second := show("tick"); strings.Contains(second, "auto-take") {
		t.Errorf("the second tick announced again:\n%s", second)
	}
	view := show("card", id)
	if !strings.Contains(view, "taken automatically by laptop") {
		t.Errorf("card:\n%s", view)
	}
	// Let the card finish, so no agent outlives the test.
	for end := time.Now().Add(30 * time.Second); !strings.Contains(view, "card_done"); view = show("card", id) {
		if time.Now().After(end) {
			t.Fatalf("the card never reached done:\n%s", view)
		}
		time.Sleep(100 * time.Millisecond)
		show("tick")
	}
}

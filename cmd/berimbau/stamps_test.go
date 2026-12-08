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

// TestStoredStampsKeepTheirFormat: the built binary writes and prints times in
// time.Time's formats, in run files and in --json output, though they are stamp.Wall.
// `go test -v` prints the session.
func TestStoredStampsKeepTheirFormat(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config)
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"),
		"[[step]]\nid = \"build\"\nagents = [{ name = \"hello\" }]\ngate = \"human\"\n")
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	agent := filepath.Join(root, ".berimbau", "agents", "hello")
	write(t, agent, "#!/bin/sh\necho hello\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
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
	// stamped requires each key to hold an RFC 3339 time, as time.Time marshals one.
	stamped := func(doc string, keys ...string) {
		t.Helper()
		for _, key := range keys {
			re := regexp.MustCompile(`"` + key + `": ?"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)"`)
			if !re.MatchString(doc) {
				t.Errorf("%s is not an RFC 3339 time in:\n%s", key, doc)
			}
		}
	}

	show("update", "--yes")
	id := strings.Fields(show("new", "demo card", "--take"))[0]
	var view card
	for end := time.Now().Add(20 * time.Second); view.Status != "awaiting_human" && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		show("tick")
		c.ok(&view, "card", id)
	}
	show("status")
	stamped(show("inbox", "--json"), "at")
	show("approve", id)
	show("tick")
	stamped(show("card", id, "--json"), "ts", "started_at", "ended_at", "deadline", "at")
	if out := show("report", id); !regexp.MustCompile(`started: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z · duration`).MatchString(out) {
		t.Errorf("report does not show the start in UTC")
	}
	for name, keys := range map[string][]string{"spec.json": {"launch_by"}, "proc.json": {"started_at", "deadline"}, "exit.json": {"ended_at"}} {
		paths, err := filepath.Glob(filepath.Join(root, ".berimbau", "runs", id, "*", name))
		if err != nil || len(paths) != 1 {
			t.Fatalf("%s: %v, %v", name, paths, err)
		}
		data, err := os.ReadFile(paths[0])
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %s", name, data)
		stamped(string(data), keys...)
	}
}

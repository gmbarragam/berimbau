package cli_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSteerCommand: the four things steer says, with and without the card, and --json.
func TestSteerCommand(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": `while [ ! -f "$BERIMBAU_PROJECT/go" ]; do sleep 0.02; done`})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "a card")

	says := func(want string, args ...string) {
		t.Helper()
		out, errOut, code := p.run(append([]string{"steer"}, args...)...)
		if code != 0 || out != c.ID+": "+want+"\n" {
			t.Errorf("steer %v: exit %d, %q %s, want %q", args, code, out, errOut, want)
		}
	}
	says("recorded; the next run gets it in its feedback", c.ID, "before the run")

	type result struct {
		Card string `json:"card"`
		Run  string `json:"run"`
		When string `json:"when"`
	}
	var r result
	p.run("tick")
	p.ok(&r, "steer", c.ID, "as json")
	if r.Card != c.ID || r.Run == "" || r.When != "" {
		t.Fatalf("json %+v", r)
	}
	unknown := "sent to run " + r.Run + "; the runner does not say it reads it, and if it does not a later run gets it"
	says(unknown, "one argument")
	progress := filepath.Join(p.root, ".berimbau", "runs", c.ID, r.Run, "progress.json")
	write(t, progress, `{"steer":"after_tool"}`, 0o644)
	says("sent to run "+r.Run+", read after the current tool", c.ID, "two arguments")
	write(t, progress, `{"steer":"after_turn"}`, 0o644)
	says("sent to run "+r.Run+", read after the current turn", "one argument again")

	if out, _, _ := p.run("card", c.ID); !strings.Contains(out, "pending steer: as json\n") {
		t.Errorf("card does not list the pending message:\n%s", out)
	}
	if _, _, code := p.run("steer"); code == 0 {
		t.Error("steer with no message was accepted")
	}

	write(t, filepath.Join(p.root, "go"), "", 0o644)
	for end := time.Now().Add(20 * time.Second); c.Status != "done"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("card never got done: %+v", c)
		}
		p.run("tick")
		p.ok(&c, "card", c.ID)
	}
}

// TestSteerRefusedInsideARun: an agent or a check cannot steer a card.
func TestSteerRefusedInsideARun(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	t.Setenv("BERIMBAU_CONTRACT", "1")
	before := p.pages()
	_, errOut, code := p.run("steer", c.ID, "hello")
	if code != 1 || !strings.Contains(errOut, "people commands cannot run inside an agent or a check") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if n := p.pages() - before; n != 0 {
		t.Fatalf("a refused steer wrote %d pages", n)
	}
}

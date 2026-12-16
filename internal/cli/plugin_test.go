package cli_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type keyedCard struct {
	ID, Title, Status, Key string
	Consent                *struct{ By string }
	Approvals              []struct {
		By         string
		AnsweredBy string `json:"answered_by"`
	}
	SentBack *struct {
		By         string
		AnsweredBy string `json:"answered_by"`
	} `json:"sent_back"`
}

const gatedPlan = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\ngate = \"human\"\nnext = \"build\"\n\n[[step]]\nid = \"build\"\n"

func TestAddKeyOnTheCommandLine(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.ok(&struct{}{}, "update", "--yes")
	var first, again keyedCard
	p.ok(&first, "add", "--no-take", "--key", "p:1", "first words")
	p.ok(&again, "add", "--key", "p:1", "other words")
	if again.ID != first.ID || again.Title != "first words" || again.Key != "p:1" || again.Consent != nil {
		t.Errorf("second add: %+v, want %s untaken", again, first.ID)
	}
	for _, args := range [][]string{{"--key", ""}, {"--key", "p:2", "--key", "p:3"}} {
		before := p.pages()
		if _, _, code := p.run(append([]string{"add", "x"}, args...)...); code != 1 || p.pages() != before {
			t.Errorf("add %q: exit %d, %d pages", args, code, p.pages()-before)
		}
	}
}

func TestAnsweredByShownWithActor(t *testing.T) {
	p := newProject(t, gatedPlan, map[string]string{"agents/ok": "true"})
	p.ok(&struct{}{}, "update", "--yes")
	var c keyedCard
	p.ok(&c, "add", "a card")
	atGate := func() {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			p.run("tick")
			var now keyedCard
			p.ok(&now, "card", c.ID)
			if now.Status == "awaiting_human" {
				return
			}
		}
		t.Fatal("the card never reached the gate")
	}
	atGate()
	p.ok(&struct{}{}, "back", "again", "--answered-by", "a `stranger`")
	atGate()
	if _, errOut, code := p.run("ok", "--answered-by", ""); code != 1 || !strings.Contains(errOut, "answered-by is blank") {
		t.Fatalf(`ok --answered-by "": exit %d, %s`, code, errOut)
	}
	// The card is left out: ok takes the one that waits.
	p.ok(&struct{}{}, "ok", "--answered-by", "stranger")

	var got keyedCard
	p.ok(&got, "card", c.ID)
	if len(got.Approvals) != 1 || got.Approvals[0].By != "github:ana" || got.Approvals[0].AnsweredBy != "stranger" ||
		got.SentBack == nil || got.SentBack.By != "github:ana" || got.SentBack.AnsweredBy != "a `stranger`" {
		t.Errorf("card --json: %+v %+v", got.Approvals, got.SentBack)
	}
	for command, lines := range map[string][]string{
		"card": {
			"approved: step plan by github:ana, answered by stranger (claimed)",
			"sent back: step plan to plan by github:ana, answered by a `stranger` (claimed)",
		},
		"report": {"github:ana, answered by `stranger` (claimed)", "github:ana, answered by `` a `stranger` `` (claimed)"},
	} {
		out, errOut, _ := p.run(command, c.ID)
		for _, line := range lines {
			if !strings.Contains(out, line) {
				t.Errorf("%s does not say %q\n%s%s", command, line, out, errOut)
			}
		}
	}
}

func TestJSONOutputsCarryVersion(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	check := func(when string) {
		t.Helper()
		for args, keys := range map[string][]string{
			"status": {"cards", "used", "wip"}, "inbox": {"items"},
			"status --all": {"boards"}, "inbox --all": {"boards"},
		} {
			var out map[string]any
			p.ok(&out, strings.Fields(args)...)
			if out["v"] != 1.0 {
				t.Errorf("%s: %s: v = %v", when, args, out["v"])
			}
			for _, k := range keys {
				if _, ok := out[k]; !ok {
					t.Errorf("%s: %s: no %q", when, args, k)
				}
			}
		}
	}
	check("no board registered")
	write(t, filepath.Join(p.root, "boards.toml"), fmt.Sprintf("[[board]]\npath = %q\n", p.root), 0o644)
	p.ok(&struct{}{}, "update", "--yes")
	check("one board")
	if _, errOut, code := p.run("boards", "pause", p.root); code != 0 {
		t.Fatal(errOut)
	}
	check("a paused board")
}

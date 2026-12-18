package runner_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/golden/e2e-report.md")

// e2eFiles is a board with all three roles, run by the claude kit: a planner that
// writes the card's task, a fixer behind a .md review check (fails once with a
// finding, then passes), and a checks-only validation step behind a human gate.
var e2eFiles = map[string]string{
	"board.toml": `runner = "claude"

[[step]]
id = "plan"
role = "plan"
agents = [{ name = "planner" }]
next = "fix"

[[step]]
id = "fix"
role = "execution"
agents = [{ name = "fixer" }]
exit = [{ check = "review" }]
next = "validate"

[[step]]
id = "validate"
role = "validation"
exit = [{ check = "evidence" }]
gate = "human"
`,
	"agents/planner.md":  "---\nharness: claude\nmodel: haiku\ntools: Read,Write\nmax_budget_usd: 0.1\nwrites_card: true\n---\nPlan the card.\n",
	"agents/fixer.md":    "---\nharness: claude\nmodel: sonnet\ntools: Read,Edit,Bash\nmax_budget_usd: 0.2\n---\nFix what the card asks.\n",
	"checks/review.md":   "---\nharness: claude\nmodel: opus\ntools: Read,Grep\nmax_budget_usd: 0.2\n---\nfake-scenario: check_flaky\nReview the change against the card.\n",
	"checks/evidence.md": "---\nharness: claude\nmodel: haiku\ntools: Read\nmax_budget_usd: 0.1\n---\nfake-scenario: check_pass\nConfirm the change is there.\n",
}

const finding = "fix X: it must say berimbau"

// TestEndToEnd drives the real berimbau through plan → fix ⇄ review → validate →
// approve with every agent and check run by the kit's runner and the fake claude.
func TestEndToEnd(t *testing.T) {
	b := newProject(t, e2eFiles)

	a := b.newCardBody("card A", "make the title say berimbau")
	b.waitFor(func() string { return map[bool]string{true: "y"}[b.card(a).Status == "awaiting_human"] })
	b.run("ok", a, "ship it")
	b.waitFor(func() string { return map[bool]string{true: "y"}[b.card(a).Status == "done"] })

	// The fixer ran twice; the review's finding reached the second run as feedback,
	// after the card block that holds the planner's task.
	fixes := b.runDirs(a, "fix")
	if len(fixes) != 2 {
		t.Fatalf("fixer runs: %v, want 2", fixes)
	}
	blocks := promptBlocks(t, filepath.Join(fixes[1], "prompt.md"))
	if len(blocks) != 2 || blocks[0].name != "card" || blocks[1].name != "feedback" {
		t.Fatalf("second fix prompt blocks %+v, want card then feedback", blocks)
	}
	if blocks[0].text != "card A\n\nTASK: build the thing\n" {
		t.Errorf("card block %q, want the title and the planner's task", blocks[0].text)
	}
	if !strings.Contains(blocks[1].text, finding) || strings.Contains(blocks[0].text, finding) {
		t.Errorf("feedback block %q, card block %q: want the finding in feedback only", blocks[1].text, blocks[0].text)
	}
	if first := promptBlocks(t, filepath.Join(fixes[0], "prompt.md")); len(first) != 1 || first[0].name != "card" {
		t.Errorf("first fix prompt blocks %+v, want card only", first)
	}

	// report reads the store alone: two calls give the same bytes, and the bytes
	// match the golden once ids, times, hashes and paths are normalised.
	r1, r2 := b.run("report", a), b.run("report", a)
	if r1 != r2 {
		t.Errorf("report differs between two calls:\n%s\n---\n%s", r1, r2)
	}
	got := normaliseReport(r1, b.dir)
	golden := filepath.Join("testdata", "golden", "e2e-report.md")
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("report differs from %s (rerun with -update to see):\n%s", golden, got)
	}

	// A second card is stopped mid-plan, taken and ticked again: the resumed run
	// continues the first run's claude session.
	c := b.newCardBody("card B", "fake-scenario: slow")
	b.waitFor(func() string {
		for _, p := range b.glob(".berimbau/runs/" + c + "/*/progress.json") {
			if raw, err := os.ReadFile(p); err == nil && strings.Contains(string(raw), `"turns": 1`) {
				return "y"
			}
		}
		return ""
	})
	b.run("stop", c, "test stop")
	b.waitFor(func() string { // take waits until a tick has closed the stopped run
		take := exec.Command(b.bin, "take", c)
		take.Dir, take.Env = b.dir, b.env
		return map[bool]string{true: "y"}[take.Run() == nil]
	})
	b.waitFor(func() string {
		for _, e := range b.card(c).Events {
			var d struct {
				Outcome string `json:"outcome"`
			}
			if e.Kind == "run_ended" && json.Unmarshal(e.Data, &d) == nil && d.Outcome == "done" {
				return "y"
			}
		}
		return ""
	})
	plans := b.runDirs(c, "plan")
	if len(plans) != 2 {
		t.Fatalf("plan runs of card B: %v, want 2", plans)
	}
	sid := sessionArg(t, plans[0], "--session-id")
	if sid == "" {
		t.Fatal("first run has no --session-id")
	}
	if got := sessionArg(t, plans[1], "--resume"); got != sid {
		t.Errorf("resumed run --resume %q, want the first run's --session-id %q", got, sid)
	}
	if got := sessionArg(t, plans[1], "--session-id"); got != "" {
		t.Errorf("resumed run also passed --session-id %q", got)
	}
}

func (b *board) newCardBody(title, body string) string {
	var c struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(b.run("add", title+"\n"+body, "--json")), &c); err != nil || c.ID == "" {
		b.t.Fatalf("new card: %v", err)
	}
	return c.ID
}

// runDirs lists the card's agent run dirs for a step, oldest first (run ids sort by time).
func (b *board) runDirs(card, step string) []string {
	var out []string
	for _, sys := range b.glob(".berimbau/runs/" + card + "/*/system.md") {
		raw, err := os.ReadFile(sys)
		if err == nil && strings.Contains(string(raw), "as step '"+step+"'") {
			out = append(out, filepath.Dir(sys))
		}
	}
	sort.Strings(out)
	return out
}

type block struct{ name, text string }

// promptBlocks parses a prompt.md made only of <<<name NONCE>>> … <<<end name NONCE>>> blocks.
func promptBlocks(t *testing.T, path string) []block {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	open := regexp.MustCompile(`^<<<([a-z]+) ([0-9a-f]{16})>>>$`)
	var out []block
	lines := strings.SplitAfter(string(raw), "\n")
	for i := 0; i < len(lines) && lines[i] != ""; i++ {
		m := open.FindStringSubmatch(strings.TrimSuffix(lines[i], "\n"))
		if m == nil {
			t.Fatalf("%s line %d is not a block start: %q", path, i+1, lines[i])
		}
		end := "<<<end " + m[1] + " " + m[2] + ">>>\n"
		var text strings.Builder
		for i++; i < len(lines) && lines[i] != end; i++ {
			text.WriteString(lines[i])
		}
		if i == len(lines) {
			t.Fatalf("%s: block %s never ends", path, m[1])
		}
		out = append(out, block{m[1], text.String()})
	}
	return out
}

// sessionArg is the value of opt in the run's claude call (the scribe's call has neither).
func sessionArg(t *testing.T, runDir, opt string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(runDir, "fake-claude.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var e struct {
			Argv []string `json:"argv"`
		}
		if json.Unmarshal(line, &e) != nil || len(e.Argv) == 0 {
			continue
		}
		for i, a := range e.Argv {
			if a == opt && i+1 < len(e.Argv) {
				return e.Argv[i+1]
			}
		}
	}
	return ""
}

var (
	ulidRE = regexp.MustCompile(`\b[0-9a-hjkmnp-tv-z]{26}\b`)
	timeRE = regexp.MustCompile(`\b\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z\b`)
	durRE  = regexp.MustCompile(`(duration |, )(\d+h)?(\d+m)?\d+s\b`)
	shaRE  = regexp.MustCompile(`\(sha [0-9a-f]{12}\)`)
	headRE = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
)

// normaliseReport replaces what changes between runs: ids (numbered by first
// appearance), times, durations, agent hashes (they cover the runner's bytes), git
// heads and the project path.
func normaliseReport(s, dir string) string {
	s = strings.ReplaceAll(s, dir, "<project>")
	ids := map[string]string{}
	s = ulidRE.ReplaceAllStringFunc(s, func(id string) string {
		if _, ok := ids[id]; !ok {
			ids[id] = "<id" + strconv.Itoa(len(ids)+1) + ">"
		}
		return ids[id]
	})
	s = timeRE.ReplaceAllString(s, "<time>")
	s = durRE.ReplaceAllString(s, "${1}<dur>")
	s = shaRE.ReplaceAllString(s, "(sha <sha>)")
	return headRE.ReplaceAllString(s, "<head>")
}

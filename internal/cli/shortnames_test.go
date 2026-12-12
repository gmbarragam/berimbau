package cli_test

import (
	"strings"
	"testing"
)

// body reads a card's text through card --json.
func (p *project) body(id string) string {
	p.t.Helper()
	var v struct{ Body string }
	p.ok(&v, "card", id)
	return v.Body
}

const newNotice = "berimbau: \"new\" is now \"add\"; the old name stops working in the next version\n"
const approveNotice = "berimbau: \"approve\" is now \"ok\"; the old name stops working in the next version\n"

func TestAddCreatesAndTakes(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	out, errOut, code := p.run("add", "ship it", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("add: exit %d, stderr %q", code, errOut)
	}
	var c card
	p.ok(&c, "card", p.listed()[0])
	if c.Title != "ship it" || c.Consent == nil || c.Consent.By != "github:ana" {
		t.Errorf("card after add: %+v\n%s", c, out)
	}
}

func TestAddSplitsTitleAndBody(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "title line\nbody line\nmore")
	if c.Title != "title line" {
		t.Errorf("title = %q", c.Title)
	}
	if got := p.body(c.ID); got != "body line\nmore" {
		t.Errorf("body = %q", got)
	}
	p.ok(&c, "add", "ship", "it")
	if c.Title != "ship it" {
		t.Errorf("words as separate args: title = %q", c.Title)
	}
}

func TestAddNeedsWords(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	_, errOut, code := p.run("add")
	if code != 1 || !strings.Contains(errOut, "usage: berimbau add <words>") {
		t.Errorf("add with no words: exit %d, %q", code, errOut)
	}
	before := p.pages()
	_, errOut, code = p.run("add", "\nbody only")
	if code != 1 || !strings.Contains(errOut, "title is empty") || p.pages() != before {
		t.Errorf("add with an empty title: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
	}
}

func TestAddTakeFailureKeepsCard(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"}) // no update: no active flow
	_, errOut, code := p.run("add", "kept")
	if code != 1 || !strings.Contains(errOut, "is created, but not taken") {
		t.Fatalf("add: exit %d, %q", code, errOut)
	}
	if out := p.text("status"); !strings.Contains(out, "kept") {
		t.Errorf("the card does not exist after the failed take:\n%s", out)
	}
}

func TestAddRefusedInsideAgent(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	t.Setenv("BERIMBAU_CONTRACT", "1")
	_, errOut, code := p.run("add", "nope")
	if code != 1 || !strings.Contains(errOut, "people commands") || p.pages() != 0 {
		t.Errorf("add in an agent: exit %d, %q, %d pages", code, errOut, p.pages())
	}
}

func TestOkApprovesTheOneWaitingCard(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	var c card
	p.ok(&c, "ok")
	if c.ID != id || count(p.card(id), "approved") != 1 {
		t.Errorf("ok: %+v, events %v", c, p.card(id).kinds())
	}
}

func TestOkWithCardAndNote(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	p.run("update", "--yes")
	if _, errOut, code := p.run("ok", id[:8], "looks", "good"); code != 0 {
		t.Fatalf("ok with a prefix: exit %d, %q", code, errOut)
	}
	c := p.card(id)
	if count(c, "approved") != 1 {
		t.Errorf("events %v", c.kinds())
	}
	if v := p.text("card", id, "--json"); !strings.Contains(v, "looks good") {
		t.Errorf("the note is not stored:\n%s", v)
	}
}

func TestOkAnswersAgentNeedsHuman(t *testing.T) {
	p, id := heldWithQuestion(t, "which database?")
	if _, errOut, code := p.run("ok"); code != 0 {
		t.Fatalf("ok on a held card: exit %d, %q", code, errOut)
	}
	if c := p.card(id); count(c, "approved") != 1 {
		t.Errorf("events %v", c.kinds())
	}
}

func TestOkWithNoneWaiting(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	check := func(when string) {
		t.Helper()
		before := p.pages()
		_, errOut, code := p.run("ok")
		if code != 1 || !strings.Contains(errOut, "nothing waits for you to approve") || p.pages() != before {
			t.Errorf("%s: exit %d, %q, %d new pages", when, code, errOut, p.pages()-before)
		}
	}
	check("empty board")
	p.newID("not taken")
	check("a card nobody took")
}

func TestOkWithSeveralFailsAndNamesThem(t *testing.T) {
	p, first := parked(t, gateOnly, nil)
	var c card
	p.ok(&c, "add", "second gated")
	p.tickUntil(c.ID, "awaiting_human")
	before := p.pages()
	_, errOut, code := p.run("ok")
	if code != 1 || p.pages() != before {
		t.Fatalf("ok with two waiting: exit %d, %d new pages", code, p.pages()-before)
	}
	for _, want := range []string{first + "  gated work  (gate, step review)\n", c.ID + "  second gated  (gate, step review)\n", "name one: berimbau ok <card>\n"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errOut)
		}
	}
	if count(p.card(first), "approved")+count(p.card(c.ID), "approved") != 0 {
		t.Error("a card was approved")
	}
}

func TestOkUnknownCard(t *testing.T) {
	p, _ := parked(t, gateOnly, nil)
	_, okErr, okCode := p.run("ok", "nosuch")
	_, apErr, apCode := p.run("approve", "nosuch")
	if okCode != 1 || apCode != 1 || strings.TrimPrefix(okErr, "berimbau ok: ") != strings.TrimPrefix(strings.TrimPrefix(apErr, approveNotice), "berimbau approve: ") {
		t.Errorf("ok: %d %q; approve: %d %q", okCode, okErr, apCode, apErr)
	}
}

func TestOkOnlyGatesIDecide(t *testing.T) {
	p, theirs := parked(t, gateOnly, nil)
	p.ok(&card{}, "assign", theirs, "github:bob") // bob's now: ana does not decide it
	var mine card
	p.ok(&mine, "add", "mine")
	p.tickUntil(mine.ID, "awaiting_human")
	if _, errOut, code := p.run("ok"); code != 0 {
		t.Fatalf("ok: exit %d, %q", code, errOut)
	}
	if count(p.card(mine.ID), "approved") != 1 || count(p.card(theirs), "approved") != 0 {
		t.Errorf("mine %v, theirs %v", p.card(mine.ID).kinds(), p.card(theirs).kinds())
	}
}

func TestOldNamesPrintTheNewName(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	out, errOut, code := p.run("approve", id)
	if code != 0 || errOut != approveNotice || strings.Contains(out, "is now") {
		t.Errorf("approve: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if count(p.card(id), "approved") != 1 {
		t.Error("approve did not approve")
	}
	out, errOut, code = p.run("new", "x")
	if code != 0 || errOut != newNotice || strings.Contains(out, "is now") {
		t.Errorf("new: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	// The notice comes also when the command then fails on usage.
	if _, errOut, code = p.run("new"); code != 1 || !strings.HasPrefix(errOut, newNotice) {
		t.Errorf("new with no title: exit %d, %q", code, errOut)
	}
	out, errOut, code = p.run("new", "--help")
	if code != 0 || errOut != "" || strings.Contains(out, "is now") || !strings.Contains(out, "Deprecated: use `berimbau add`") {
		t.Errorf("new --help: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	out, _, _ = p.run("approve", "--help")
	if !strings.Contains(out, "Deprecated: use `berimbau ok`") {
		t.Errorf("approve --help: %q", out)
	}
}

func TestHiddenAliasesNotListed(t *testing.T) {
	p := newProject(t, twoSteps, nil)
	overview, _, _ := p.run("help")
	_, usage, _ := p.run()
	for name, text := range map[string]string{"overview": overview, "usage": usage} {
		for _, want := range []string{"berimbau add <words>", "berimbau ok [<card>]"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		for _, bad := range []string{"berimbau new", "berimbau approve"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s still lists %q", name, bad)
			}
		}
	}
}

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

func TestAddNoTake(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "t\nbody")
	if c.Title != "t" || p.body(c.ID) != "body" || c.Consent != nil {
		t.Errorf("add --no-take: title %q, body %q, consent %+v", c.Title, p.body(c.ID), c.Consent)
	}
	before := p.pages()
	_, errOut, code := p.run("add", "--no-take")
	if code != 1 || !strings.Contains(errOut, "usage: berimbau add <words>") || p.pages() != before {
		t.Errorf("add --no-take with no words: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
	}
	_, errOut, code = p.run("add", "--no-take", "\nbody")
	if code != 1 || !strings.Contains(errOut, "title is empty") || p.pages() != before {
		t.Errorf("add --no-take with an empty title: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
	}
	var a, b card
	p.ok(&a, "add", "--no-take", "twice")
	p.ok(&b, "add", "--no-take", "twice")
	if a.ID == b.ID {
		t.Errorf("two identical calls made one card: %s", a.ID)
	}
}

func TestAddNoTakeInsideAgent(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	t.Setenv("BERIMBAU_CONTRACT", "1")
	out, errOut, code := p.run("add", "--no-take", "x", "--json")
	if code != 0 {
		t.Fatalf("add --no-take in an agent: exit %d, %q", code, errOut)
	}
	var c card
	p.ok(&c, "card", p.listed()[0])
	if c.Title != "x" || c.Consent != nil {
		t.Errorf("card: %+v\n%s", c, out)
	}
}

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
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	p.fake.SetDirty(true) // the flow is active, and this checkout cannot take on it
	_, errOut, code := p.run("add", "kept")
	if code != 1 || !strings.Contains(errOut, "is created, but not taken") {
		t.Fatalf("add: exit %d, %q", code, errOut)
	}
	if out := p.text("status"); !strings.Contains(out, "kept") {
		t.Errorf("the card does not exist after the failed take:\n%s", out)
	}
}

// A card nobody can take is not created: add says what to run instead.
func TestAddWithoutActiveFlowCreatesNothing(t *testing.T) {
	const want = "berimbau add: no active flow: run `berimbau update --yes` first (berimbau help flow)\n"
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	for _, args := range [][]string{{"add", "a"}, {"add", "a"}, {"add", "--no-take", "a"}} {
		out, errOut, code := p.run(args...)
		if code != 1 || out != "" || errOut != want {
			t.Errorf("%v: exit %d, %q, %q", args, code, out, errOut)
		}
		if ids := p.listed(); len(ids) != 0 {
			t.Errorf("%v: status --json lists %v", args, ids)
		}
	}
	if p.pages() != 0 {
		t.Errorf("%d pages written", p.pages())
	}
	if _, errOut, code := p.run("add", "   "); code != 1 || !strings.Contains(errOut, "title is empty") {
		t.Errorf("an empty title: exit %d, %q", code, errOut)
	}
	p.ok(&struct{}{}, "update", "--yes")
	p.ok(&card{}, "add", "a")
	if ids := p.listed(); len(ids) != 1 {
		t.Errorf("after update: cards %v", ids)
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
	before := p.pages()
	_, errOut, code := p.run("ok", "nosuch")
	if code != 1 || !strings.HasPrefix(errOut, "berimbau ok: ") || p.pages() != before {
		t.Errorf("ok nosuch: exit %d, %q, %d new pages", code, errOut, p.pages()-before)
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

func TestRemovedNamesNameTheNewOne(t *testing.T) {
	p, id := parked(t, gateOnly, nil)
	before := p.pages()
	for _, c := range []struct {
		args      []string
		old, want string
	}{
		{[]string{"new", "x"}, "new", "add"},
		{[]string{"approve", id}, "approve", "ok"},
		{[]string{"reject", id, "why"}, "reject", "back"},
		{[]string{"new"}, "new", "add"},
		{[]string{"new", "--help"}, "new", "add"},
		{[]string{"approve", "--help"}, "approve", "ok"},
		{[]string{"reject", "--help"}, "reject", "back"},
		{[]string{"help", "new"}, "new", "add"},
		{[]string{"help", "approve"}, "approve", "ok"},
		{[]string{"help", "reject"}, "reject", "back"},
	} {
		out, errOut, code := p.run(c.args...)
		want := `unknown command "` + c.old + `": use "berimbau ` + c.want + `"`
		if code != 1 || out != "" || !strings.Contains(errOut, want) || p.pages() != before {
			t.Errorf("%v: exit %d, stdout %q, stderr %q, %d new pages", c.args, code, out, errOut, p.pages()-before)
		}
	}
	_, errOut, code := p.run("nope")
	if code != 1 || !strings.HasPrefix(errOut, "berimbau: unknown command \"nope\"\n") {
		t.Errorf("nope: exit %d, %q", code, errOut)
	}
}

func TestHiddenAliasesNotListed(t *testing.T) {
	p := newProject(t, twoSteps, nil)
	overview, _, _ := p.run("help")
	_, usage, _ := p.run("nope")
	for name, text := range map[string]string{"overview": overview, "usage": usage} {
		for _, want := range []string{"berimbau add <words>", "berimbau ok [<card>]"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
		for old := range map[string]bool{"new": true, "approve": true, "reject": true} {
			if bad := "berimbau " + old; strings.Contains(text, bad) {
				t.Errorf("%s still lists %q", name, bad)
			}
		}
	}
}

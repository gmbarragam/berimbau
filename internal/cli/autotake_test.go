package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/config"
)

const autoSteps = "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\n"

// autoProject is a project with an active flow whose config has auto_take on.
func autoProject(t *testing.T, board string) *project {
	t.Helper()
	p := newProject(t, board, map[string]string{"agents/ok": "true"})
	p.autoTake(true)
	var v any
	p.ok(&v, "update", "--yes")
	return p
}

func (p *project) autoTake(on bool) {
	p.t.Helper()
	line := "auto_take = false\n"
	if on {
		line = "auto_take = true\n"
	}
	write(p.t, filepath.Join(p.root, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\n"+line, 0o644)
}

// text runs a command without --json and requires success.
func (p *project) text(args ...string) string {
	p.t.Helper()
	out, errOut, code := p.run(args...)
	if code != 0 {
		p.t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
	}
	return out
}

func (p *project) newID(args ...string) string {
	p.t.Helper()
	var c card
	p.ok(&c, append([]string{"add", "--no-take"}, args...)...)
	return c.ID
}

func TestStatusAndInboxSayNotYours(t *testing.T) {
	p := autoProject(t, autoSteps)
	anas := p.newID("ana's card")
	as := func(login string) {
		write(t, filepath.Join(p.root, "config.toml"),
			"identity = \""+login+"\"\nmachine = \"laptop\"\nauto_take = true\n", 0o644)
	}
	as("github:bob")
	bobs := p.newID("bob's card")
	as("github:ana")

	const said = "not yours: take it or assign it"
	// Text shows a short id, which both ids here may share: the titles tell them apart.
	// status prints a card's lines under its title's, inbox one line per item.
	status := p.text("status")
	a, b := strings.Index(status, "ana's card"), strings.Index(status, "bob's card")
	// The newer card, bob's, is listed first.
	if b < 0 || a < b || strings.Count(status, said) != 1 || !strings.Contains(status[b:a], said) {
		t.Errorf("status: want it said under bob's card only:\n%s", status)
	}
	inbox := p.text("inbox")
	for _, line := range strings.Split(inbox, "\n") {
		if strings.Contains(line, "card") && strings.Contains(line, said) != strings.Contains(line, "bob's card") {
			t.Errorf("inbox: want it said of bob's card only:\n%s", inbox)
		}
	}
	if !strings.Contains(inbox, said) {
		t.Errorf("inbox says nothing of bob's card:\n%s", inbox)
	}
	for _, cmd := range []string{"status", "inbox"} {
		out := p.text(cmd, "--json")
		if !strings.Contains(out, said+" (`berimbau take "+bobs+"`)") ||
			strings.Contains(out, said+" (`berimbau take "+anas+"`)") {
			t.Errorf("%s --json: want it said of %s and not of %s:\n%s", cmd, bobs, anas, out)
		}
	}
}

func TestTickPrintsAutoTake(t *testing.T) {
	p := autoProject(t, autoSteps)
	first := p.newID("first card\nsecond line")
	out := p.text("tick")
	line := "auto-take: took card " + first + " \"first card\" (auto_take = true in config.toml)\n"
	notice := "auto-take: every card taken runs an agent and spends tokens; set auto_take = false in " +
		filepath.Join(p.root, "config.toml") + " to stop (shown once)\n"
	if !strings.HasPrefix(out, line+notice+first+"  ") {
		t.Errorf("tick printed:\n%s\nwant first:\n%s%s", out, line, notice)
	}

	second := p.newID("second card")
	var res struct {
		Cards []struct {
			Card      string
			AutoTaken bool `json:"auto_taken"`
		}
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		out := p.text("tick", "--json")
		if strings.Contains(out, "auto_taken") {
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatalf("card %s was never taken", second)
		}
	}
	taken := 0
	for _, c := range res.Cards {
		if c.AutoTaken {
			taken++
			if c.Card != second {
				t.Errorf("auto_taken is on %s, want %s", c.Card, second)
			}
		}
	}
	if taken != 1 {
		t.Errorf("%d cards say auto_taken: %+v", taken, res)
	}

	third := p.newID("third card")
	var said string
	for end := time.Now().Add(30 * time.Second); !strings.Contains(said, "auto-take: took card "+third); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("card %s was never taken", third)
		}
		said = p.text("tick")
	}
	if strings.Contains(said, "shown once") {
		t.Errorf("the cost was said again:\n%s", said)
	}
	for _, id := range []string{first, second, third} {
		p.tickUntilDone(id)
	}
}

func (p *project) tickUntilDone(id string) {
	p.t.Helper()
	var c card
	for end := time.Now().Add(30 * time.Second); c.Status != "done"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			p.t.Fatalf("card %s: %+v", id, c)
		}
		p.text("tick")
		p.ok(&c, "card", id)
	}
}

func TestNewSaysAutoTake(t *testing.T) {
	const note = "auto-take is on here: the next tick takes it"
	p := autoProject(t, autoSteps)
	if out := p.text("add", "--no-take", "free"); !strings.Contains(out, note) {
		t.Errorf("add --no-take:\n%s", out)
	}
	if out := p.text("add", "mine"); strings.Contains(out, note) {
		t.Errorf("add:\n%s", out)
	}
	p.autoTake(false)
	if out := p.text("add", "--no-take", "off"); strings.Contains(out, note) {
		t.Errorf("add --no-take with auto_take off:\n%s", out)
	}

	heavy := autoProject(t, "[[step]]\nid = \"work\"\nweight = 3\nagents = [{ name = \"ok\" }]\n")
	if out := heavy.text("add", "--no-take", "heavy"); strings.Contains(out, note) {
		t.Errorf("add --no-take of a card too heavy for wip:\n%s", out)
	}
}

func TestCardShowsAutoTake(t *testing.T) {
	p := autoProject(t, plainSteps+"gate = \"human\"\n")
	id := p.newID("a card")
	p.text("tick")
	if out := p.text("card", id); !strings.Contains(out, "\ntaken automatically by laptop (checkout ") {
		t.Errorf("card:\n%s", out)
	}
	var c struct{ Consent struct{ Auto bool } }
	p.ok(&c, "card", id)
	if !c.Consent.Auto {
		t.Error("card --json lacks consent.auto")
	}
}

func TestNoAutoTakeInsideContract(t *testing.T) {
	p := autoProject(t, autoSteps)
	id := p.newID("a card")
	t.Setenv("BERIMBAU_CONTRACT", "1")
	out := p.text("tick")
	var c card
	p.ok(&c, "card", id)
	if c.Consent != nil || len(c.Events) != 1 || strings.Contains(out, "auto-take") {
		t.Errorf("tick under BERIMBAU_CONTRACT took the card: %v\n%s", c.kinds(), out)
	}
}

// With wip 1 the second free card waits for the first one's slot: the watch must not
// stop between them. The idle --forever watch takes a card created while it idles.
func TestWatchStaysForFreeCard(t *testing.T) {
	p := autoProject(t, autoSteps)
	first, second := p.newID("one"), p.newID("two")
	out, errOut, code := p.run("tick", "--watch", "--interval", "1s")
	for _, id := range []string{first, second} {
		var c card
		p.ok(&c, "card", id)
		if code != 0 || c.Status != "done" {
			t.Fatalf("watch: exit %d, card %s is %s\n%s%s", code, id, c.Status, out, errOut)
		}
	}

	var later string
	out, errOut, code = p.watchForever(func(_ int, out, errOut string) bool {
		if later == "" && strings.Contains(errOut, idleSays) {
			later = p.newID("made while idle")
		}
		return later != "" && strings.Contains(out, "auto-take: took card "+later) && strings.Count(errOut, idleSays) == 2
	})
	var c card
	p.ok(&c, "card", later)
	if code != 0 || c.Status != "done" || strings.Count(errOut, resumeSays) != 1 {
		t.Errorf("exit %d, card %s\n%s%s", code, c.Status, out, errOut)
	}
}

func TestInitWritesAutoTakeConfig(t *testing.T) {
	r := newRepo(t)
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	t.Setenv("BERIMBAU_CONFIG", path)
	fakeGH(t, "") // no gh: init then writes a local: identity
	who := localUser(t)
	out := r.ok("init", "--runner", "claude")
	for _, want := range []string{"wrote " + path, "auto_take = true", "auto_take = false", `identity = "` + who + `" written to`} {
		if !strings.Contains(out, want) {
			t.Errorf("init output lacks %q:\n%s", want, out)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Each tick takes the free cards", "spends tokens", "\nauto_take = true\n"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("config.toml lacks %q:\n%s", want, got)
		}
	}
	write(t, path, strings.Replace(string(got), who, "github:ana", 1), 0o644)
	if c, err := config.Load(path, r.root); err != nil || !c.AutoTake {
		t.Errorf("the written config: %+v, %v", c, err)
	}
}

func TestInitRunnerNoneSpendsNoTokens(t *testing.T) {
	for _, c := range []struct{ name, gh, identity string }{
		{name: "no gh", identity: `identity = "` + localUser(t) + `"`},
		{name: "gh logged in", gh: "echo ana\n", identity: `# identity = "github:your-login"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepo(t)
			path := filepath.Join(t.TempDir(), "config.toml")
			t.Setenv("BERIMBAU_CONFIG", path)
			fakeGH(t, c.gh)
			out := r.ok("init", "--runner", "none")
			wants := []string{"wrote " + path, "auto_take = false", "spend no tokens"}
			if c.gh == "" {
				wants = append(wants, c.identity+" written to")
			}
			for _, want := range wants {
				if !strings.Contains(out, want) {
					t.Errorf("init output lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "runs an agent and spends tokens") {
				t.Errorf("init says these agents spend tokens:\n%s", out)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), "\nauto_take = false\n"+c.identity+"\n") || strings.Contains(string(got), "\nauto_take = true\n") {
				t.Errorf("config.toml:\n%s", got)
			}
			if c.gh != "" {
				return // the identity is gh's, on first use
			}
			if cfg, err := config.Load(path, r.root); err != nil || cfg.AutoTake {
				t.Errorf("the written config: %+v, %v", cfg, err)
			}
		})
	}
}

// A second init reads the config a none init wrote, which holds auto_take already.
func TestInitAfterRunnerNoneKeepsItsConfig(t *testing.T) {
	first := newRepo(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("BERIMBAU_CONFIG", path)
	fakeGH(t, "")
	first.ok("init", "--runner", "none")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	second := newRepo(t)
	t.Setenv("BERIMBAU_CONFIG", path)
	out := second.ok("init", "--runner", "none")
	if !strings.Contains(out, "auto-take is off") || !strings.Contains(out, "set auto_take = true") {
		t.Errorf("init output:\n%s", out)
	}
	if got, _ := os.ReadFile(path); string(got) != string(before) {
		t.Errorf("init changed the config:\n%s", got)
	}
}

func TestInitKeepsExistingConfig(t *testing.T) {
	for _, runner := range []string{"none", "claude"} {
		for _, line := range []string{"", "auto_take = false\n", "auto_take = true\n"} {
			r := newRepo(t)
			path := os.Getenv("BERIMBAU_CONFIG")
			before := "# mine\nidentity = \"github:ana\"\n" + line
			write(t, path, before, 0o644)
			out := r.ok("init", "--runner", runner)

			wants, lacks := []string{"was not changed", "auto-take is off", "set auto_take = true"}, []string{"say who you are", "add the line"}
			if line == "auto_take = true\n" {
				wants = []string{"was not changed", "auto-take is on", "set auto_take = false"}
				if runner == "none" {
					wants = append(wants, "spend no tokens")
					lacks = append(lacks, "each one spends tokens")
				} else {
					wants = append(wants, "each one spends tokens")
				}
			}
			for _, want := range wants {
				if !strings.Contains(out, want) {
					t.Errorf("%s, %q: init output lacks %q:\n%s", runner, line, want, out)
				}
			}
			for _, lack := range lacks {
				if strings.Contains(out, lack) {
					t.Errorf("%s, %q: init output has %q:\n%s", runner, line, lack, out)
				}
			}
			if got, _ := os.ReadFile(path); string(got) != before {
				t.Errorf("init changed the config:\n%s", got)
			}
		}
	}
}

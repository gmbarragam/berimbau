package cli_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow"
)

// machine is the projects registered in one boards.toml.
type panelMachine struct {
	t        *testing.T
	projects []*project
	ticks    chan time.Time // unbuffered unless a test says otherwise
}

// panelWorld writes a config and a boards.toml beside it, with extra paths after the
// projects, and makes that config the machine's.
func panelWorld(t *testing.T, projects []*project, extra ...string) *panelMachine {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "config.toml")
	write(t, config, "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", config)
	var registry strings.Builder
	var paths []string
	for _, p := range projects {
		paths = append(paths, p.root)
	}
	for _, path := range append(paths, extra...) {
		registry.WriteString("[[board]]\npath = \"" + path + "\"\n")
	}
	write(t, filepath.Join(dir, "boards.toml"), registry.String(), 0o644)
	return &panelMachine{t: t, projects: projects, ticks: make(chan time.Time)}
}

func (m *panelMachine) repo(root string) flow.Repo {
	for _, p := range m.projects {
		if p.root == root {
			return p.fake
		}
	}
	return m.projects[0].fake
}

// panel runs a session on the typed keys and returns every screen it drew.
func (m *panelMachine) panel(steps ...any) string {
	m.t.Helper()
	var out, errb bytes.Buffer
	code := cli.PanelSession(keys(steps...), &out, &errb, 200, 60, m.ticks, m.repo)
	if code != 0 || errb.Len() > 0 {
		m.t.Fatalf("panel: exit %d\nstderr %s\nscreens %s", code, errb.String(), out.String())
	}
	return out.String()
}

// in runs f with p as the working directory, as a person in that checkout.
func (m *panelMachine) in(p *project, f func()) {
	m.t.Helper()
	m.t.Chdir(p.root)
	f()
}

func (m *panelMachine) cards(p *project) (titles []string) {
	m.t.Helper()
	var out struct{ Cards []struct{ Title string } }
	m.in(p, func() { p.ok(&out, "status") })
	for _, c := range out.Cards {
		titles = append(titles, c.Title)
	}
	return titles
}

// oneGate is a machine of one board with one card waiting at its gate.
func oneGate(t *testing.T) (*panelMachine, *project, string) {
	t.Helper()
	p, id := parked(t, gateOnly, nil)
	return panelWorld(t, []*project{p}), p, id
}

func assertHas(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Fatalf("no %q in:\n%s", w, out)
		}
	}
}

func TestPanelOKApproves(t *testing.T) {
	m, p, id := oneGate(t)
	out := m.panel("o", "y", "q")
	assertHas(t, out, "waits for you", `ok "gated work" at step review? [y/N]`, "o ok · b back · a add")
	if got := p.card(id).Approvals; len(got) != 1 {
		t.Fatalf("approvals %+v\n%s", got, out)
	}
}

func TestPanelOKNotConfirmed(t *testing.T) {
	m, p, id := oneGate(t)
	before := p.card(id).kinds()
	assertHas(t, m.panel("o", "n", "q"), "ok not confirmed")
	if got := p.card(id).kinds(); !slices.Equal(got, before) {
		t.Fatalf("events %v, were %v", got, before)
	}
}

func TestPanelBackWritesReason(t *testing.T) {
	p, id := parked(t, asking, askScript) // back needs a step with an agent to redo
	m := panelWorld(t, []*project{p})
	said := m.panel("b", "first line\rsecond line", "\x04", "q")
	out, _, _ := p.run("card", id, "--json")
	if !strings.Contains(out, `first line\nsecond line`) {
		t.Fatalf("no reason in the card; the panel said:\n%s", lastScreen(said))
	}
}

func TestPanelBackCancelledOrEmpty(t *testing.T) {
	m, p, id := oneGate(t)
	before := p.card(id).kinds()
	assertHas(t, m.panel("b", "why", "\x1b", "q"), "back cancelled")
	assertHas(t, m.panel("b", "  \r ", "\x04", "q"), "a reason is required")
	if got := p.card(id).kinds(); !slices.Equal(got, before) {
		t.Fatalf("events %v, were %v", got, before)
	}
}

func TestPanelQuits(t *testing.T) {
	m, p, id := oneGate(t)
	before := p.card(id).kinds()
	for _, steps := range [][]any{{"q"}, {"\x03"}, {}, {"o", "\x03"}, {"o"}, {"\x1b"}} {
		m.panel(steps...)
	}
	if got := p.card(id).kinds(); !slices.Equal(got, before) {
		t.Fatalf("events %v, were %v", got, before)
	}
}

func TestPanelRefusesChangedCard(t *testing.T) {
	for name, steps := range map[string]func(m *panelMachine, change func()) []any{
		"ok":   func(_ *panelMachine, change func()) []any { return []any{change, "o", "y", "q"} },
		"back": func(_ *panelMachine, change func()) []any { return []any{change, "b", "why", "\x04", "q"} },
		"during the confirmation, with a tick": func(m *panelMachine, change func()) []any {
			m.ticks = make(chan time.Time, 1)
			return []any{"o", func() { change(); m.ticks <- time.Time{} }, "y", "q"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, p, id := oneGate(t)
			changed := func() {
				if _, errOut, code := p.run("assign", id, "github:ana"); code != 0 {
					t.Errorf("assign: %s", errOut)
				}
			}
			out := m.panel(steps(m, changed)...)
			assertHas(t, out, "changed since it was listed")
			if c := p.card(id); len(c.Approvals) != 0 || c.Status != "awaiting_human" {
				t.Fatalf("written: %+v\n%s", c, out)
			}
		})
	}
}

func TestPanelSelectionFollowsCardOnRefresh(t *testing.T) {
	m, p, first := oneGate(t)
	var second card
	out := m.panel(func() {
		m.in(p, func() {
			p.ok(&second, "add", "newer work")
			p.tickUntil(second.ID, "awaiting_human")
		})
		m.ticks <- time.Time{}
	}, "o", "y", "q")
	assertHas(t, out, "newer work", `ok "gated work"`)
	if a, b := p.card(first).Approvals, p.card(second.ID).Approvals; len(a) != 1 || len(b) != 0 {
		t.Fatalf("approvals %v and %v\n%s", a, b, out)
	}
}

// twoBoards is a machine of two boards that take cards.
func twoBoards(t *testing.T) (*panelMachine, *project, *project) {
	t.Helper()
	a, b := newProject(t, gateOnly, nil), newProject(t, gateOnly, nil)
	m := panelWorld(t, []*project{a, b})
	for _, p := range m.projects {
		m.in(p, func() { p.run("update", "--yes") })
	}
	return m, a, b
}

func TestPanelAdd(t *testing.T) {
	m, a, b := twoBoards(t)
	out := m.panel("a", "new card\rits body", "\x04", "2", "q")
	assertHas(t, out, "add to which board?")
	if got := m.cards(a); len(got) != 0 {
		t.Fatalf("on the first board: %v", got)
	}
	var list struct{ Cards []struct{ ID, Title string } }
	m.in(b, func() { b.ok(&list, "status") })
	if len(list.Cards) != 1 || list.Cards[0].Title != "new card" {
		t.Fatalf("second board: %+v\n%s", list, out)
	}
	m.in(b, func() {
		if c := b.card(list.Cards[0].ID); c.Consent == nil {
			t.Fatalf("not taken: %+v", c)
		}
	})
	// Nothing typed, cancelled, and cancelled at the pick.
	assertHas(t, m.panel("a", "\x04", "q"), "a title is required")
	assertHas(t, m.panel("a", "text", "\x1b", "q"), "add cancelled")
	assertHas(t, m.panel("a", "text", "\x04", "\x1b", "q"), "add cancelled")
	if got := append(m.cards(a), m.cards(b)...); len(got) != 1 {
		t.Fatalf("cards %v", got)
	}
}

func TestPanelAddBoardWithoutFlow(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	m := panelWorld(t, []*project{p})
	assertHas(t, m.panel("a", "card", "\x04", "q"), "no active flow")
}

func TestPanelTwoBoardsOneBroken(t *testing.T) {
	good, id := parked(t, gateOnly, nil)
	bad := newProject(t, "nonsense = [", nil)
	gone := filepath.Join(t.TempDir(), "gone")
	m := panelWorld(t, []*project{good, bad}, gone)
	out := m.panel("o", "y", "q")
	assertHas(t, out, "error: the board does not load", "missing (no .berimbau/ there)", "gone")
	m.in(good, func() {
		if got := good.card(id).Approvals; len(got) != 1 {
			t.Fatalf("approvals %+v\n%s", got, out)
		}
	})
}

// short runs a session on a terminal of 10 lines and returns every screen it drew.
func (m *panelMachine) short(steps ...any) string {
	m.t.Helper()
	var out, errb bytes.Buffer
	if code := cli.PanelSession(keys(steps...), &out, &errb, 200, 10, m.ticks, m.repo); code != 0 || errb.Len() > 0 {
		m.t.Fatalf("panel: exit %d\nstderr %s\nscreens %s", code, errb.String(), out.String())
	}
	return out.String()
}

func TestPanelScrollsPastTheLastRow(t *testing.T) {
	var gone []string
	for _, name := range []string{"gone-1", "gone-2", "gone-3", "last-gone"} {
		gone = append(gone, filepath.Join(t.TempDir(), name))
	}
	down, up := strings.Repeat("j", 40), "k"
	t.Run("after the last card", func(t *testing.T) {
		p, _ := parked(t, gateOnly, nil)
		m := panelWorld(t, []*project{p}, gone...)
		if first := lastScreen(m.short()); strings.Contains(first, "last-gone") {
			t.Fatalf("the list fits:\n%s", first)
		}
		assertHas(t, lastScreen(m.short(down)), "last-gone", "missing (no .berimbau/ there)")
		// One k undoes one line, however often j was pressed at the end.
		if at, back := lastScreen(m.short(down)), lastScreen(m.short(down, up)); at == back {
			t.Fatalf("k did not move:\n%s", back)
		}
		assertHas(t, lastScreen(m.short(down, strings.Repeat("k", 40))), "waits for you", "> ")
	})
	t.Run("with no card", func(t *testing.T) {
		m := panelWorld(t, nil, gone...)
		assertHas(t, lastScreen(m.short(down)), "last-gone")
		assertHas(t, lastScreen(m.short(down, strings.Repeat("k", 40))), "waits for you")
	})
}

func TestPanelRetriesPRAfterTick(t *testing.T) {
	m, p, id := oneGate(t)
	write(t, filepath.Join(p.root, ".berimbau", "runs", id, "workspace"), t.TempDir()+"\n", 0o644)
	opened := filepath.Join(t.TempDir(), "opened")
	fakeGH(t, "test -f "+opened+" || { echo 'no pull requests found' >&2; exit 1; }\necho https://example.test/pr/7")
	out := m.panel("\r", "\x1b", "p", func() {
		write(t, opened, "", 0o644)
		m.ticks <- time.Time{}
	}, "p", "q")
	assertHas(t, out, "p is not available here", "no pull requests found", "opened https://example.test/pr/7")
}

func TestPanelNoBoards(t *testing.T) {
	m := panelWorld(t, nil)
	out := m.panel("o", "\r", "p", "q")
	assertHas(t, out, "no boards registered", "o is not available here", "p is not available here")
}

func TestPanelSameCardIDOnTwoBoards(t *testing.T) {
	a, id := parked(t, gateOnly, nil)
	b := newProject(t, gateOnly, nil)
	if err := os.RemoveAll(filepath.Join(b.root, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(b.root, ".berimbau"), os.DirFS(filepath.Join(a.root, ".berimbau"))); err != nil {
		t.Fatal(err)
	}
	b.fake = a.fake
	m := panelWorld(t, []*project{a, b})
	out := m.panel("j", "o", "y", "q")
	var first, second card
	m.in(a, func() { first = a.card(id) })
	m.in(b, func() { second = b.card(id) })
	if len(first.Approvals)+len(second.Approvals) != 1 || len(second.Approvals) != 1 {
		t.Fatalf("approvals %v and %v\n%s", first.Approvals, second.Approvals, out)
	}
}

func TestPanelUnavailableKey(t *testing.T) {
	bobs := newProject(t, strings.ReplaceAll(gateOnly, "github:ana", "github:bob"), nil)
	var c card
	bobs.run("update", "--yes")
	bobs.ok(&c, "add", "not mine")
	bobs.tickUntil(c.ID, "awaiting_human")
	free := newProject(t, gateOnly, nil)
	free.run("update", "--yes")
	free.run("add", "no gate yet", "--no-take")
	m := panelWorld(t, []*project{free, bobs})
	// The untaken card waits; bob's gate is only listed under its board.
	out := m.panel("o", "j", "o", "q")
	if got := strings.Count(out, "o is not available here"); got < 2 {
		t.Fatalf("%d refusals:\n%s", got, out)
	}
	m.in(bobs, func() {
		if got := bobs.card(c.ID).Approvals; len(got) != 0 {
			t.Fatalf("approved %v", got)
		}
	})
}

func TestPanelDetailAndPR(t *testing.T) {
	m, p, id := oneGate(t)
	assertHas(t, m.panel("\r", "p", "\x1b", "q"), "esc back", id, "p is not available here")

	work := t.TempDir()
	write(t, filepath.Join(p.root, ".berimbau", "runs", id, "workspace"), work+"\n", 0o644)
	called := filepath.Join(t.TempDir(), "called")
	fakeGH(t, "echo \"$*\" >>"+called+"\necho https://example.test/pr/7")
	out := m.panel("\r", "p", "q")
	assertHas(t, out, "PR: https://example.test/pr/7", "opened https://example.test/pr/7")
	if got, err := os.ReadFile(called); err != nil || !strings.Contains(string(got), "pr view --web") {
		t.Fatalf("gh was called with %q, %v", got, err)
	}
}

func TestPanelStripsControlCharacters(t *testing.T) {
	p := newProject(t, gateOnly, nil)
	p.run("update", "--yes")
	p.run("add", "evil \x1b]0;title\x07 card")
	m := panelWorld(t, []*project{p})
	out := m.panel("\r", "q")
	if strings.Contains(out, "\x1b]") || strings.Contains(out, "\x07") {
		t.Fatalf("control characters drawn: %q", out)
	}
	assertHas(t, out, "evil")
}

func TestNoArgsPrintsEveryBoard(t *testing.T) {
	good := newProject(t, gateOnly, nil)
	bad := newProject(t, "nonsense = [", nil)
	m := panelWorld(t, []*project{good, bad})
	m.in(good, func() {})
	var out, errb bytes.Buffer
	if code := cli.Main(nil, strings.NewReader(""), &out, &errb, m.repo); code != 0 || errb.Len() > 0 {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
	assertHas(t, out.String(), good.root+"\n", bad.root, "error", "machine (wip")
}

func TestNoArgsNoBoards(t *testing.T) {
	m := panelWorld(t, nil)
	var out, errb bytes.Buffer
	if code := cli.Main(nil, strings.NewReader(""), &out, &errb, m.repo); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
	assertHas(t, out.String(), "no boards registered")
}

func TestNoArgsInsideAgent(t *testing.T) {
	m, p, id := oneGate(t)
	before := p.card(id).kinds()
	t.Setenv("BERIMBAU_CONTRACT", "1")
	var out, errb bytes.Buffer
	if code := cli.Main(nil, io.MultiReader(strings.NewReader("oy")), &out, &errb, m.repo); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
	assertHas(t, out.String(), "gated work")
	if got := p.card(id).kinds(); !slices.Equal(got, before) {
		t.Fatalf("events %v, were %v", got, before)
	}
}

func TestNoArgsBadRegistry(t *testing.T) {
	m := panelWorld(t, nil)
	write(t, filepath.Join(filepath.Dir(os.Getenv("BERIMBAU_CONFIG")), "boards.toml"), "[[board", 0o644)
	var out, errb bytes.Buffer
	if code := cli.Main(nil, strings.NewReader(""), &out, &errb, m.repo); code == 0 || !strings.Contains(errb.String(), "boards") {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
}

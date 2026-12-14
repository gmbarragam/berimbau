package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGraphFormats(t *testing.T) {
	p := flowProject(t)
	out := func(args ...string) string {
		t.Helper()
		out, errOut, code := p.run(append([]string{"graph"}, args...)...)
		if code != 0 || errOut != "" {
			t.Fatalf("graph %v: exit %d, stderr %q", args, code, errOut)
		}
		return out
	}
	mermaid := out()
	if !strings.HasPrefix(mermaid, "flowchart LR\n") || mermaid != out("--format", "mermaid") {
		t.Errorf("the default is not mermaid:\n%s", mermaid)
	}
	if dot := out("--format=dot"); !strings.HasPrefix(dot, "digraph") {
		t.Errorf("dot:\n%s", dot)
	}
	if text := out("--format", "text"); text != "build ─▸ done\n" {
		t.Errorf("text %q", text)
	}
}

func TestGraphCard(t *testing.T) {
	p := flowProject(t)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "a card")
	for end := time.Now().Add(20 * time.Second); c.Status != "done"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("card never got done: %+v", c)
		}
		p.run("tick")
		p.ok(&c, "card", c.ID)
	}
	var fresh card
	p.ok(&fresh, "add", "--no-take", "another")
	// The shortest prefix of c that is not also fresh's.
	n := 1
	for strings.HasPrefix(fresh.ID, c.ID[:n]) {
		n++
	}
	for id, want := range map[string]string{c.ID[:n]: "build ✓ ─▸ done ●\n", fresh.ID: "build ● ─▸ done\n"} {
		out, errOut, code := p.run("graph", "--card", id, "--format", "text")
		if code != 0 || !strings.HasPrefix(out, want) {
			t.Errorf("graph --card %s: exit %d, stderr %q, stdout %q, want %q", id, code, errOut, out, want)
		}
	}
	out, _, _ := p.run("graph", "--card", c.ID)
	for _, want := range []string{`nnew -->|"1x"| s0`, `s0 -->|"✓ · 1x"| ndone`, "class s0 visited", "class ndone current"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
}

// TestGraphCardRetried ticks a card to review, where the check fails it once and the
// second run asks for a person, and reads the whole text drawing.
func TestGraphCardRetried(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	var b strings.Builder
	for _, s := range []string{
		`id = "plan"` + "\n" + `agents = [{ name = "ok" }]` + "\n" + `next = "build"`,
		`id = "build"` + "\n" + `agents = [{ name = "ok" }]` + "\n" + `exit = [{ check = "tests" }]` + "\n" + `next = "pr"`,
		`id = "pr"` + "\n" + `agents = [{ name = "ok" }]` + "\n" + `next = "review"`,
		`id = "review"` + "\n" + `agents = [{ name = "fixer" }]` + "\n" + `exit = [{ check = "review" }]` + "\n" + `max_attempts = 3` + "\n" + `next = "validate"`,
		`id = "validate"` + "\n" + `exit = [{ check = "tests" }]`,
	} {
		b.WriteString("[[step]]\n" + s + "\n\n")
	}
	p := newProject(t, b.String(), map[string]string{
		"agents/ok":     "true",
		"agents/fixer":  "if [ -e " + marker + " ]; then exit 76; fi\n: > " + marker,
		"checks/tests":  "true",
		"checks/review": "echo 'no test for partial payment'\nexit 1",
	})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "partial payment")
	for end := time.Now().Add(30 * time.Second); c.Status != "awaiting_human"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("card never waited for a person: %+v", c)
		}
		p.run("tick")
		p.ok(&c, "card", c.ID)
	}
	text, errOut, code := p.run("graph", "--card", c.ID, "--format", "text")
	want := "plan ✓ ─▸ build ✓ ─▸ pr ✓ ─▸ review ● ─▸ validate ─▸ done\n" +
		"                             ↺ review ✗ 1/3: \"no test for partial payment\"\n" +
		"                             ● awaiting_human: agent_needs_human\n" +
		"                             ✗ exhausted → waits for you → back goes to review\n"
	if code != 0 || text != want {
		t.Errorf("exit %d, stderr %q, got\n%s\nwant\n%s", code, errOut, text, want)
	}
	mermaid, _, _ := p.run("graph", "--card", c.ID)
	for _, want := range []string{`s3 -.->|"✗ retry, up to 3x · 1x"| s3`, `s3 -.->|"✗ asks for you · 1x"| nhuman`, "class s3,nhuman current"} {
		if !strings.Contains(mermaid, want) {
			t.Errorf("no %q in\n%s", want, mermaid)
		}
	}
	t.Logf("\n%s\n%s", text, mermaid)
}

func TestGraphRefusals(t *testing.T) {
	refused := func(t *testing.T, p *project, want string, args ...string) {
		t.Helper()
		out, errOut, code := p.run(append([]string{"graph"}, args...)...)
		if code != 1 || out != "" || !strings.Contains(errOut, want) {
			t.Errorf("graph %v: exit %d, stdout %q, stderr %q, want %q", args, code, out, errOut, want)
		}
	}
	t.Run("arguments", func(t *testing.T) {
		p := flowProject(t)
		const usage = "usage: berimbau graph [--card <card>] [--format mermaid|dot|text]"
		for want, args := range map[string][]string{
			`unknown format "svg"`: {"--format", "svg"},
			`unknown format ""`:    {"--format="},
			"graph has no --json":  {"--json"},
			"too many arguments":   {"build"},
			"--card needs":         {"--card="},
		} {
			refused(t, p, want, args...)
			refused(t, p, usage, args...)
		}
	})
	t.Run("cards", func(t *testing.T) {
		p := flowProject(t)
		p.run("update", "--yes")
		var a, b card
		p.ok(&a, "add", "--no-take", "one")
		p.ok(&b, "add", "--no-take", "two")
		refused(t, p, "zzz", "--card", "zzz")
		refused(t, p, "card", "--card", a.ID[:1]) // both ids start with it
	})
	t.Run("no project", func(t *testing.T) {
		p := flowProject(t)
		t.Chdir(t.TempDir())
		refused(t, p, "no .berimbau/ directory")
	})
	t.Run("broken board", func(t *testing.T) {
		p := flowProject(t)
		write(t, filepath.Join(p.root, ".berimbau", "board.toml"), flowBoard+"next = \"nowhere\"\n", 0o644)
		refused(t, p, "is not a step")
	})
}

// TestGraphWritesNothing: without --card, graph needs no config.toml and runs inside an
// agent; with it, the project and the store are unchanged.
func TestGraphWritesNothing(t *testing.T) {
	p := flowProject(t)
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "a card")
	unchanged := func(args ...string) {
		t.Helper()
		before := tree(t, p.root)
		if _, errOut, code := p.run(args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, errOut)
		}
		if after := tree(t, p.root); !slices.Equal(before, after) {
			t.Errorf("%v changed the project:\n%v\n%v", args, before, after)
		}
	}
	t.Setenv("BERIMBAU_CONTRACT", "1")
	unchanged("graph", "--card", c.ID)
	unchanged("graph", "--card", c.ID, "--format", "text")

	if err := os.Remove(filepath.Join(p.root, "config.toml")); err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	t.Setenv("HOME", empty)
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(empty, "config.toml"))
	home := tree(t, empty)
	for _, format := range []string{"mermaid", "dot", "text"} {
		unchanged("graph", "--format", format)
	}
	if after := tree(t, empty); !slices.Equal(home, after) {
		t.Errorf("HOME changed: %v", after)
	}
}

package runner_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// files lists every path under the project, git's own included.
func (j *jailed) files() (out []string) {
	j.t.Helper()
	err := filepath.WalkDir(j.project, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out = append(out, p+"\x00"+string(b))
		return err
	})
	if err != nil {
		j.t.Fatal(err)
	}
	return out
}

// missing names the files of a that b does not hold with the same content.
func missing(a, b []string) (out []string) {
	for _, f := range a {
		if !slices.Contains(b, f) {
			name, _, _ := strings.Cut(f, "\x00")
			out = append(out, name)
		}
	}
	return out
}

func TestCanRun(t *testing.T) {
	const claude = "harness: claude\n"
	const chain = "harness: claude, pi\nmodel: {claude: opus, pi: local/m}\n"
	for _, tc := range []struct {
		name, frontmatter string
		fakes             []string
		exit              int
		says              []string
	}{
		{"claude here", claude, []string{"claude"}, 0, nil},
		{"claude missing", claude, nil, 75, []string{"claude is not on PATH"}},
		{"second of a chain", chain, []string{"pi"}, 0, nil},
		{"whole chain missing", chain, nil, 75, []string{"claude: claude is not on PATH", "pi: pi is not on PATH"}},
		{"agy here", "harness: agy\n", []string{"agy"}, 0, nil},
		{"invalid file", "harness: nope\n", []string{"claude"}, 75, []string{"unknown harness"}},
		{"no ai-jail", claude + "sandbox: ai-jail\n", []string{"claude"}, 75, []string{"ai-jail is not installed"}},
		{"sandboxed", claude + "sandbox: ai-jail\n", []string{"claude", "ai-jail", "bwrap"}, 0, nil},
	} {
		for _, what := range []string{"agent", "check"} {
			t.Run(tc.name+"/"+what, func(t *testing.T) {
				j := newJailed(t, tc.fakes...)
				md := filepath.Join(j.board, what+".md")
				model := "model: opus\n"
				if strings.Contains(tc.frontmatter, "model:") {
					model = ""
				}
				mustWrite(t, md, "---\n"+model+"tools: Read\nmax_budget_usd: 0.5\n"+tc.frontmatter+"---\nwork\n")
				before := j.files()
				exit, out := j.canRun(what, md)
				if exit != tc.exit {
					t.Fatalf("exit %d, want %d: %s", exit, tc.exit, out)
				}
				for _, s := range tc.says {
					if !strings.Contains(out, s) {
						t.Errorf("output %q lacks %q", out, s)
					}
				}
				if got := lines(j.harness); len(got) != 0 {
					t.Errorf("a harness was started: %q", got)
				}
				if after := j.files(); !slices.Equal(after, before) {
					t.Errorf("can-run changed the project: gone %q, new %q", missing(before, after), missing(after, before))
				}
				if ents, err := os.ReadDir(j.runDir); err != nil || len(ents) != 1 {
					t.Errorf("run dir holds %v, %v; want card.md alone", ents, err)
				}
			})
		}
	}
}

func TestCanRunArguments(t *testing.T) {
	j := newJailed(t, "claude")
	if exit, out := j.canRun("agent", filepath.Join(j.board, "none.md")); exit != 75 || !strings.Contains(out, "cannot read") {
		t.Errorf("a missing file: exit %d, %s", exit, out)
	}
	for _, args := range [][]string{{"can-run", "foo", "x"}, {"can-run", "agent"}, {"can-run", "agent", "a", "b"}} {
		c := exec.Command(filepath.Join(j.kit, "runner"), args...)
		c.Dir, c.Env = j.project, j.env
		out, _ := c.CombinedOutput()
		if code := c.ProcessState.ExitCode(); code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", args, code, out)
		}
	}
}

func (j *jailed) canRun(what, md string) (int, string) {
	j.t.Helper()
	c := exec.Command(filepath.Join(j.kit, "runner"), "can-run", what, md)
	c.Dir, c.Env = j.project, j.env
	out, err := c.CombinedOutput()
	if c.ProcessState == nil {
		j.t.Fatalf("runner: %v", err)
	}
	return c.ProcessState.ExitCode(), string(out)
}

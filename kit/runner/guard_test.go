package runner_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const granted = ".berimbau/checks/tests"

// guards runs both harnesses' guards on one project.
type guards struct {
	t                       *testing.T
	runner, project, runDir string
}

func newGuards(t *testing.T) *guards {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not on PATH")
	}
	runner, err := filepath.Abs("runner")
	if err != nil {
		t.Fatal(err)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &guards{t, runner, project, filepath.Join(project, ".berimbau", "runs", "c", "r")}
	for _, dir := range []string{g.runDir, filepath.Join(project, ".berimbau", "checks")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func (g *guards) run(stdin []byte, env []string, args ...string) string {
	g.t.Helper()
	c := exec.Command(g.runner, args...)
	c.Env = append([]string{"PATH=" + os.Getenv("PATH"), "BERIMBAU_PROJECT=" + g.project}, env...)
	c.Stdin = strings.NewReader(string(stdin))
	out, err := c.Output()
	if err != nil {
		g.t.Fatalf("%v: %v", args, err)
	}
	return string(out)
}

// claude is why claude's hook denies the call, or "".
func (g *guards) claude(tool, key, value, grant, tree string) string {
	g.t.Helper()
	if tree == "" {
		tree = g.project
	}
	call, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": map[string]string{key: value}, "cwd": tree})
	out := g.run(call, []string{"BERIMBAU_ALLOWED=" + grant, "BERIMBAU_WORKSPACE=" + tree}, "guard-claude", g.runDir)
	if out != "" && !strings.Contains(out, `"permissionDecision": "deny"`) {
		g.t.Fatalf("the hook may only deny: %s", out)
	}
	return out
}

// agy is why agy's hook denies the call, or "".
func (g *guards) agy(name, key, value, grant, tree string) string {
	g.t.Helper()
	if tree == "" {
		tree = g.project
	}
	allowed := []string{}
	if grant != "" {
		allowed = append(allowed, grant)
	}
	dir := g.t.TempDir()
	config, _ := json.Marshal(map[string]any{"tools": []string{"write_to_file", "run_command"}, "any_bash": true,
		"allow": []string{}, "deny": []string{}, "roots": []string{tree, g.runDir}, "task_md": "",
		"board": filepath.Join(g.project, ".berimbau"), "allowed": allowed})
	if err := os.WriteFile(filepath.Join(dir, "guard.json"), config, 0o600); err != nil {
		g.t.Fatal(err)
	}
	call, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"name": name, "args": map[string]string{key: value}}})
	out := g.run(call, nil, "guard", dir)
	if strings.Contains(out, `"allow"`) {
		return ""
	}
	return out
}

// denied reports whether both harnesses refuse a write of path; they must agree.
func (g *guards) denied(path, grant, tree string) bool {
	g.t.Helper()
	claude := g.claude("Edit", "file_path", path, grant, tree) != ""
	if write := g.claude("Write", "file_path", path, grant, tree) != ""; write != claude {
		g.t.Errorf("%s: claude's Edit and Write differ", path)
	}
	if agy := g.agy("write_to_file", "TargetFile", path, grant, tree) != ""; agy != claude {
		g.t.Errorf("%s (grant %q): claude denies %v, agy %v", path, grant, claude, agy)
	}
	return claude
}

func TestGrantOpensOnlyItsPath(t *testing.T) {
	t.Parallel()
	g := newGuards(t)
	want := func(path, grant, tree string, denied bool) {
		t.Helper()
		if got := g.denied(path, grant, tree); got != denied {
			t.Errorf("%s with grant %q in %q: denied %v, want %v", path, grant, tree, got, denied)
		}
	}
	want(granted, "", "", true)
	want(granted, granted, "", false)
	want("main.go", "", "", false)
	want(".agents/hooks.json", granted, "", true)
	for _, path := range []string{".berimbau/board.toml", ".BERIMBAU/board.toml", granted + "2"} {
		want(path, granted, "", true)
	}
	// From a work tree elsewhere the grant opens its own copy, never the project's board.
	other := t.TempDir()
	want(granted, granted, other, false)
	want(filepath.Join(g.project, granted), granted, other, true)
	// A work tree may itself live under a .berimbau.
	under := filepath.Join(g.project, ".berimbau", "trees", "c")
	if err := os.MkdirAll(under, 0o755); err != nil {
		t.Fatal(err)
	}
	want("main.go", "", under, false)
	want(".berimbau/board.toml", "", under, true)
	want(filepath.Join(g.project, ".berimbau", "board.toml"), "", under, true)
	// A link is judged by where it leads.
	if err := os.Symlink("../board.toml", filepath.Join(g.project, granted)); err != nil {
		t.Fatal(err)
	}
	want(granted, granted, "", true)
}

func TestClaudeGuardRunFilesAndBash(t *testing.T) {
	t.Parallel()
	g := newGuards(t)
	for name, denied := range map[string]bool{"task.md": false, "settings.json": true, "meta.json": true, "steer/x.txt": true} {
		if got := g.claude("Write", "file_path", filepath.Join(g.runDir, name), "", "") != ""; got != denied {
			t.Errorf("%s: denied %v", name, got)
		}
	}
	for command, denied := range map[string]bool{
		"cp x .berimbau/board.toml": true, "git rm .berimbau/board.toml": true, "ls && rm -rf .berimbau": true,
		"git -C . checkout main -- .berimbau/board.toml": true, "mv .berimbau/runs/../board.toml x": true,
		"sh .berimbau/checks/tests": false, "go build -o .berimbau/runs/bin/berimbau ./cmd/berimbau": false,
		"git add .berimbau/checks/tests": false, "cp x .berimbau/checks/tests": false, "git checkout main": false,
	} {
		if got := g.claude("Bash", "command", command, granted, "") != ""; got != denied {
			t.Errorf("%q: denied %v", command, got)
		}
	}
	for _, raw := range []string{"", "{", "{}", `{"tool_name":"Write","tool_input":{}}`} {
		if out := g.run([]byte(raw), nil, "guard-claude", g.runDir); !strings.Contains(out, "the guard failed") {
			t.Errorf("malformed input %q: %q", raw, out)
		}
	}
}

func TestClaudeGuardBashWrites(t *testing.T) {
	t.Parallel()
	g := newGuards(t)
	refused := func(command string) bool { return g.claude("Bash", "command", command, granted, "") != "" }
	writes := []string{"echo x | tee %s", "sed -i s/a/b/ %s", "env cp a %s", "command cp a %s"}
	for _, op := range []string{">", ">>", "2>", "&>", ">|"} {
		writes = append(writes, "go test ./... "+op+"%s", "go test ./... "+op+" %s")
	}
	for _, command := range writes {
		for path, denied := range map[string]bool{".berimbau/board.toml": true, granted: false} {
			if c := strings.Replace(command, "%s", path, 1); refused(c) != denied {
				t.Errorf("%q: denied %v", c, !denied)
			}
		}
	}
	for _, command := range []string{"cat .berimbau/board.toml", "grep x < .berimbau/board.toml",
		"go test ./... > /tmp/out", "sed -n 1p .berimbau/board.toml"} {
		if refused(command) {
			t.Errorf("%q: denied", command)
		}
	}
}

func TestAgyGuardCommandAndBadGrantLines(t *testing.T) {
	t.Parallel()
	g := newGuards(t)
	for command, denied := range map[string]bool{
		"git add " + granted: false, "git add " + granted + " .berimbau/board.toml": true,
		"cat " + granted + "2": true, "cat /x/" + granted: true, "cat " + granted + "/../../board.toml": true,
	} {
		if got := g.agy("run_command", "CommandLine", command, granted, "") != ""; got != denied {
			t.Errorf("%q: denied %v", command, got)
		}
	}
	bad := "*\n.berimbau/*\n.berimbau/runs/x\n/etc/passwd\n.berimbau/../x\n" + granted
	for path, denied := range map[string]bool{".berimbau/*": true, ".berimbau/runs/x": true, granted: false} {
		if got := g.claude("Write", "file_path", path, bad, "") != ""; got != denied {
			t.Errorf("%s with bad grant lines: denied %v", path, got)
		}
	}
}

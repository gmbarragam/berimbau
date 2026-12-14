package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// copyWorld is a project on the file store, run with BERIMBAU_CONFIG unset so that
// boards.toml is what picks its config, and a second config that names another store.
func copyWorld(t *testing.T) (p *project, dest, registry string) {
	t.Helper()
	p = newProject(t, plainSteps, nil)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	os.Unsetenv("BERIMBAU_CONFIG") // newProject's Setenv restores it
	dir := filepath.Join(xdg, "berimbau")
	write(t, filepath.Join(dir, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	registry = filepath.Join(dir, "boards.toml")
	write(t, registry, fmt.Sprintf("[[board]]\npath = %q\n", p.root), 0o644)
	dest = filepath.Join(dir, "team.toml")
	write(t, dest, fmt.Sprintf("identity = \"github:ana\"\nmachine = \"laptop\"\n[store]\nroot = %q\n", t.TempDir()), 0o644)
	return p, dest, registry
}

func TestCopyStoreCommand(t *testing.T) {
	p, dest, registry := copyWorld(t)
	p.ok(&struct{}{}, "update", "--yes")
	var first, second card
	p.ok(&first, "add", "--no-take", "first card")
	p.ok(&second, "add", "--no-take", "second card")

	var out struct {
		Copied, Already, Ignored *int
		Config, Next             string
	}
	p.ok(&out, "copy-store", dest)
	// The flow version and the two cards.
	if out.Copied == nil || out.Already == nil || out.Ignored == nil || *out.Copied != 3 || *out.Already != 0 || *out.Ignored != 0 {
		t.Fatalf("counts = %+v", out)
	}
	if out.Config != dest || !strings.Contains(out.Next, fmt.Sprintf("set config = %q in the [[board]] entry with path = %q in %s", dest, p.root, registry)) {
		t.Fatalf("config %q, next %q", out.Config, out.Next)
	}
	stdout, stderr, code := p.run("copy-store", dest)
	if code != 0 || !strings.Contains(stdout, "copied 0 pages, 3 already there, 0 ignored\nthe source store is untouched. Next: set config = ") {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}

	write(t, registry, fmt.Sprintf("[[board]]\npath = %q\nconfig = %q\n", p.root, dest), 0o644)
	if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", "store")); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code = p.run("status")
	if code != 0 || !strings.Contains(stdout, "first card") || !strings.Contains(stdout, "second card") {
		t.Fatalf("status after the switch: exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestCopyStoreNextStep: a project that is not registered is told to add its entry, and
// BERIMBAU_CONFIG is said to override boards.toml.
func TestCopyStoreNextStep(t *testing.T) {
	p, dest, registry := copyWorld(t)
	write(t, registry, "", 0o644)
	var out struct{ Next string }
	p.ok(&out, "copy-store", dest)
	if !strings.Contains(out.Next, fmt.Sprintf("add a [[board]] entry with path = %q and config = %q to %s", p.root, dest, registry)) ||
		strings.Contains(out.Next, "BERIMBAU_CONFIG") {
		t.Errorf("next = %q", out.Next)
	}
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(p.root, "config.toml"))
	p.ok(&out, "copy-store", dest)
	if !strings.Contains(out.Next, "BERIMBAU_CONFIG is set and overrides boards.toml") || !strings.Contains(out.Next, registry) {
		t.Errorf("next = %q", out.Next)
	}
}

func TestCopyStoreRefusals(t *testing.T) {
	p, dest, registry := copyWorld(t)
	dir := filepath.Dir(dest)
	same := filepath.Join(dir, "same.toml")
	write(t, same, "identity = \"github:ana\"\n", 0o644)
	down := filepath.Join(dir, "down.toml")
	write(t, filepath.Join(dir, "key"), "aim_nobody\n", 0o600)
	write(t, down, "identity = \"github:ana\"\n[store]\nkind = \"ai-memory\"\nurl = \"http://127.0.0.1:1\"\nkey_file = \"key\"\n", 0o644)
	missing := filepath.Join(dir, "missing.toml")

	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 1, "missing arguments"},
		{[]string{missing}, 1, "no config file " + missing},
		{[]string{same}, 1, "the board already uses this store"},
		{[]string{down}, 3, "unreachable"},
	} {
		stdout, stderr, code := p.run(append([]string{"copy-store"}, tc.args...)...)
		if code != tc.code || !strings.Contains(stderr, tc.want) || stdout != "" {
			t.Errorf("copy-store %v: exit %d, stdout %q, stderr %q; want exit %d and %q", tc.args, code, stdout, stderr, tc.code, tc.want)
		}
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("the missing config was written")
	}
	t.Setenv("BERIMBAU_CONTRACT", "1")
	if _, stderr, code := p.run("copy-store", dest); code != 1 || !strings.Contains(stderr, "inside an agent or a check") {
		t.Errorf("in an agent: exit %d, %q; boards.toml %s", code, stderr, registry)
	}
}

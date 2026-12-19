package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// machineWorld is a repository with an empty boards.toml, a fake systemctl with its unit
// file written, a state directory, and a binary under HOME that uninstall takes for itself.
type machineWorld struct {
	*repo
	unit, state, binary, log string
}

func newMachine(t *testing.T) *machineWorld {
	t.Helper()
	r := newRepo(t)
	log, unit := fakeSystemctl(t)
	state := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", state)
	m := &machineWorld{repo: r, unit: unit, state: filepath.Join(state, "berimbau"),
		binary: filepath.Join(os.Getenv("HOME"), ".local", "bin", "berimbau"), log: log}
	write(t, m.unit, "[Service]\n", 0o644)
	write(t, filepath.Join(m.state, "launch.lock"), "", 0o644)
	write(t, m.binary, "binary", 0o755)
	t.Cleanup(cli.SetUninstallHooks(m.binary, func(any) bool { return false }))
	return m
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func uninstall(in string, args ...string) (stdout, stderr string, code int) {
	var out, errb bytes.Buffer
	code = cli.Main(append([]string{"uninstall"}, args...), strings.NewReader(in), &out, &errb, gitrepo.New)
	return out.String(), errb.String(), code
}

func (m *machineWorld) nothingRemoved(t *testing.T) {
	t.Helper()
	for _, p := range []string{m.unit, m.state, m.binary} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func (m *machineWorld) allRemoved(t *testing.T) {
	t.Helper()
	for _, p := range []string{m.unit, m.state, m.binary} {
		if exists(p) {
			t.Errorf("%s is still there", p)
		}
	}
}

// worktree makes a card worktree under the state directory, on branch card/<name>.
func (m *machineWorld) worktree(name string) string {
	m.t.Helper()
	if !exists(filepath.Join(m.root, ".git", "refs", "heads", "main")) {
		m.commit("init")
	}
	dir := filepath.Join(m.state, "trees", "r", name)
	m.git("worktree", "add", "-q", "-b", "card/"+name, dir, "main")
	return dir
}

func (m *machineWorld) commitIn(dir, file string) {
	m.t.Helper()
	write(m.t, filepath.Join(dir, file), file, 0o644)
	m.git("-C", dir, "add", "-A")
	m.git("-C", dir, "commit", "-q", "-m", file)
}

func TestUninstallListsWhatItRemovesAndKeeps(t *testing.T) {
	m := newMachine(t)
	m.ok("init", "--runner", "none")
	out, errOut, code := uninstall("", "--yes")
	if code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	cfgDir := filepath.Dir(os.Getenv("BERIMBAU_CONFIG"))
	for _, want := range []string{m.unit, m.state, m.binary, cfgDir, "delete it by hand", ".berimbau/", m.root} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	m.allRemoved(t)
}

func TestUninstallRefusesRunningCard(t *testing.T) {
	m := newMachine(t)
	m.ok("init", "--runner", "none")
	_, id := agentBoard(t, m.repo, "sleep 3")
	passUntil(t, m.repo, id, "running")
	out, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "card "+id[:8]) || !strings.Contains(errOut, m.root) {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallRefusesUnreadableBoard(t *testing.T) {
	m := newMachine(t)
	m.ok("init", "--runner", "none")
	m.put(".berimbau/board.toml", "this is [not toml\n")
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "board "+m.root) || !strings.Contains(errOut, "cannot tell") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallRefusesDirtyWorktree(t *testing.T) {
	m := newMachine(t)
	dir := m.worktree("c1")
	write(t, filepath.Join(dir, "scratch"), "x", 0o644)
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, dir+": uncommitted changes") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallRefusesUnpushedCommits(t *testing.T) {
	m := newMachine(t)
	dir := m.worktree("c1")
	m.bareOrigin()
	m.git("-C", dir, "push", "-q", "-u", "origin", "card/c1")
	m.commitIn(dir, "more")
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "1 commits no remote has: git -C "+dir+" push -u origin card/c1") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallRefusesNoUpstreamCommitsNotInMain(t *testing.T) {
	m := newMachine(t)
	dir := m.worktree("c1")
	m.commitIn(dir, "more")
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "1 commits no remote has") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallAcceptsNoUpstreamBranchAtMain(t *testing.T) {
	m := newMachine(t)
	m.worktree("c1")
	if out, errOut, code := uninstall("", "--yes"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	m.allRemoved(t)
}

func TestUninstallAcceptsPushedClean(t *testing.T) {
	m := newMachine(t)
	dir := m.worktree("c1")
	m.commitIn(dir, "more")
	m.bareOrigin()
	m.git("-C", dir, "push", "-q", "-u", "origin", "card/c1")
	if out, errOut, code := uninstall("", "--yes"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	m.allRemoved(t)
}

func TestUninstallNamesEveryBlock(t *testing.T) {
	m := newMachine(t)
	m.ok("init", "--runner", "none")
	_, id := agentBoard(t, m.repo, "sleep 3")
	passUntil(t, m.repo, id, "running")
	dir := m.worktree("c1")
	write(t, filepath.Join(dir, "scratch"), "x", 0o644)
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "card "+id[:8]) || !strings.Contains(errOut, dir) {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallAsksOnceAndDefaultsToNo(t *testing.T) {
	m := newMachine(t)
	cli.SetUninstallHooks(m.binary, func(any) bool { return true })
	for _, answer := range []string{"\n", "n\n", "yes please\n", ""} {
		out, _, code := uninstall(answer)
		if code != 1 || !strings.Contains(out, "remove these? [y/N] ") || !strings.Contains(out, "nothing removed") {
			t.Fatalf("answer %q: exit %d:\n%s", answer, code, out)
		}
		m.nothingRemoved(t)
	}
	if out, errOut, code := uninstall("y\n"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	m.allRemoved(t)
}

func TestUninstallRefusesWithoutTerminalOrYes(t *testing.T) {
	m := newMachine(t)
	_, errOut, code := uninstall("y\n")
	if code != 1 || !strings.Contains(errOut, "confirm it from a terminal, or pass --yes") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallRefusedInsideContract(t *testing.T) {
	m := newMachine(t)
	t.Setenv("BERIMBAU_CONTRACT", "1")
	out, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "people commands cannot run inside an agent or a check") || out != "" {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	m.nothingRemoved(t)
}

func TestUninstallKeepsConfigAndProjectBoard(t *testing.T) {
	m := newMachine(t)
	m.ok("init", "--runner", "none")
	if out, errOut, code := uninstall("", "--yes"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	for _, p := range []string{os.Getenv("BERIMBAU_CONFIG"), filepath.Join(m.root, ".berimbau", "board.toml")} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestUninstallRemovesBinaryLast(t *testing.T) {
	m := newMachine(t)
	parent := filepath.Dir(m.state)
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	_, errOut, code := uninstall("", "--yes")
	if code != 1 || !strings.Contains(errOut, "machine state") || !strings.Contains(errOut, "already removed: service unit") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	if !exists(m.binary) {
		t.Error("the binary was removed before the state directory")
	}
}

func TestUninstallKeepsPackageBinary(t *testing.T) {
	m := newMachine(t)
	pkg := filepath.Join(t.TempDir(), "usr", "bin", "berimbau")
	write(t, pkg, "binary", 0o755)
	cli.SetUninstallHooks(pkg, func(any) bool { return false })
	out, errOut, code := uninstall("", "--yes")
	if code != 0 || !strings.Contains(out, "installed by a package manager; run: ") {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	if !exists(pkg) {
		t.Error("the package binary was deleted")
	}
	if exists(m.unit) || exists(m.state) {
		t.Error("the unit and the state should go")
	}
}

func TestUninstallNamesHomebrewsCommand(t *testing.T) {
	newMachine(t)
	keg := filepath.Join(t.TempDir(), "Cellar", "berimbau", "0.3.0", "bin", "berimbau")
	write(t, keg, "binary", 0o755)
	cli.SetUninstallHooks(keg, func(any) bool { return false })
	out, errOut, code := uninstall("", "--yes")
	if code != 0 || !strings.Contains(out, "run: brew services stop berimbau; brew uninstall berimbau\n") {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
	if !exists(keg) {
		t.Error("Homebrew's binary was deleted")
	}
}

func TestUninstallTwiceIsFine(t *testing.T) {
	m := newMachine(t)
	if _, errOut, code := uninstall("", "--yes"); code != 0 {
		t.Fatalf("first: exit %d:\n%s", code, errOut)
	}
	out, errOut, code := uninstall("", "--yes")
	if code != 0 {
		t.Fatalf("second: exit %d:\n%s", code, errOut)
	}
	for _, want := range []string{"already gone service unit " + m.unit, "already gone machine state " + m.state, "already gone binary " + m.binary} {
		if !strings.Contains(out, want) {
			t.Errorf("second run lacks %q:\n%s", want, out)
		}
	}
}

func TestUninstallEmptyMachine(t *testing.T) {
	m := newMachine(t)
	for _, p := range []string{m.unit, m.state, m.binary} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, code := uninstall("", "--yes")
	if code != 0 || strings.Count(out, "already gone") < 6 {
		t.Fatalf("exit %d:\n%s%s", code, out, errOut)
	}
}

func TestUninstallRejectsExtraArgsAndJSON(t *testing.T) {
	m := newMachine(t)
	for _, args := range [][]string{{"foo"}, {"--json"}} {
		_, errOut, code := uninstall("", args...)
		if code != 1 || !strings.Contains(errOut, "usage: berimbau uninstall [--yes]") {
			t.Errorf("%v: exit %d:\n%s", args, code, errOut)
		}
	}
	m.nothingRemoved(t)
}

func TestUninstallHelp(t *testing.T) {
	newRepo(t)
	for _, args := range [][]string{{"help", "uninstall"}, {"uninstall", "--help"}} {
		var out, errb bytes.Buffer
		code := cli.Main(args, strings.NewReader(""), &out, &errb, gitrepo.New)
		if code != 0 || !strings.HasPrefix(out.String(), "usage: berimbau uninstall [--yes]") {
			t.Errorf("%v: exit %d:\n%s%s", args, code, out.String(), errb.String())
		}
	}
}

func TestSurfaceHasUninstall(t *testing.T) {
	s := cli.Surface()
	for _, want := range []string{"uninstall", "uninstall --yes"} {
		if !slices.Contains(s, want) {
			t.Errorf("surface lacks %q", want)
		}
	}
	if slices.Contains(s, "uninstall --json") {
		t.Error("surface has uninstall --json")
	}
}

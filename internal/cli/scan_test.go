package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// scanWorld is a HOME of its own and a directory of projects, the working directory.
type scanWorld struct {
	t    *testing.T
	base string
	in   io.Reader
}

func newScanWorld(t *testing.T) *scanWorld {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	home := boards.Real(t.TempDir())
	cfg := filepath.Join(home, "config.toml")
	write(t, cfg, "identity = \"github:ana\"\nmachine = \"laptop\"\n", 0o644)
	for k, v := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"), "XDG_STATE_HOME": filepath.Join(home, ".state"),
		"BERIMBAU_CONFIG": cfg, "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
		"TERM":            "dumb", // typed answers, whatever the caller's TERM is
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	w := &scanWorld{t: t, base: boards.Real(t.TempDir()), in: strings.NewReader("")}
	t.Chdir(w.base)
	return w
}

func (w *scanWorld) path(name string) string { return filepath.Join(w.base, name) }

func (w *scanWorld) git(dir string, args ...string) {
	w.t.Helper()
	cmd := exec.Command(gitProg, append([]string{"-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		w.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// repo makes a repository at name with one commit.
func (w *scanWorld) repo(name string) string {
	w.t.Helper()
	dir := w.path(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		w.t.Fatal(err)
	}
	w.git(dir, "init", "-q", "-b", "main")
	w.git(dir, "commit", "-q", "--allow-empty", "-m", "first")
	return dir
}

// boardRepo is a repository whose board.toml is committed.
func (w *scanWorld) boardRepo(name string) string {
	w.t.Helper()
	dir := w.repo(name)
	writeBoardFile(w.t, dir)
	w.git(dir, "add", ".berimbau")
	w.git(dir, "commit", "-q", "-m", "board")
	return dir
}

func writeBoardFile(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, ".berimbau", "board.toml"), "# board\n", 0o644)
}

func (w *scanWorld) run(args ...string) (stdout, stderr string, code int) {
	w.t.Helper()
	var out, errb bytes.Buffer
	code = cli.Main(append([]string{"boards"}, args...), w.in, &out, &errb, gitrepo.New)
	return out.String(), errb.String(), code
}

type scanned struct {
	Registered   []struct{ Name, Path, State string }
	Unregistered []struct{ Path string }
	NoBoard      []struct {
		Path        string
		Uncommitted bool
	} `json:"no_board"`
}

func (w *scanWorld) scan(args ...string) (s scanned, raw, stderr string) {
	w.t.Helper()
	out, errOut, code := w.run(append([]string{"scan", "--json"}, args...)...)
	if code != 0 {
		w.t.Fatalf("scan %v: exit %d\n%s%s", args, code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		w.t.Fatalf("%v\n%s", err, out)
	}
	return s, out, errOut
}

// found is every path of the three groups.
func (s scanned) found() []string {
	var all []string
	for _, r := range s.Registered {
		all = append(all, r.Path)
	}
	for _, r := range s.Unregistered {
		all = append(all, r.Path)
	}
	for _, r := range s.NoBoard {
		all = append(all, r.Path)
	}
	slices.Sort(all)
	return all
}

func registerAt(t *testing.T, root string, paused bool) {
	t.Helper()
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := boards.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Add(root); err != nil {
		t.Fatal(err)
	}
	reg.SetPaused(root, paused)
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
}

// registryText is boards.toml, "" when there is none.
func registryText(t *testing.T) string {
	t.Helper()
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// treeOf is every file under dir with its mode and content.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		text := info.Mode().String()
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			text += string(b)
		}
		m[p] = text
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func sameTree(t *testing.T, before, after map[string]string) {
	t.Helper()
	for p, v := range before {
		if after[p] != v {
			t.Errorf("%s changed or went", p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s is new", p)
		}
	}
}

func TestBoardsScanGroups(t *testing.T) {
	w := newScanWorld(t)
	reg, unreg, none := w.boardRepo("a"), w.boardRepo("b"), w.repo("c")
	registerAt(t, reg, false)
	before, registry := treeOf(t, w.base), registryText(t)

	s, _, _ := w.scan()
	if len(s.Registered) != 1 || s.Registered[0].Path != reg || s.Registered[0].Name != "a" || s.Registered[0].State != "active" ||
		len(s.Unregistered) != 1 || s.Unregistered[0].Path != unreg ||
		len(s.NoBoard) != 1 || s.NoBoard[0].Path != none || s.NoBoard[0].Uncommitted {
		t.Errorf("scan --json: %+v", s)
	}
	out, errOut, code := w.run("scan")
	want := "registered:\n  a  " + reg + "  active\nunregistered:\n  " + unreg + "\nno board:\n  " + none + "\n"
	if code != 0 || out != want {
		t.Errorf("scan: exit %d\n%s%s\nwant\n%s", code, out, errOut, want)
	}
	sameTree(t, before, treeOf(t, w.base))
	if got := registryText(t); got != registry {
		t.Errorf("boards.toml changed:\n%s", got)
	}
}

func TestBoardsScanPausedAndMissing(t *testing.T) {
	w := newScanWorld(t)
	paused, gone := w.boardRepo("a"), w.boardRepo("b")
	registerAt(t, paused, true)
	registerAt(t, gone, false)
	if err := os.RemoveAll(filepath.Join(gone, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	s, _, _ := w.scan()
	if len(s.Registered) != 2 || s.Registered[0].State != "paused" || s.Registered[1].State != "missing" {
		t.Errorf("registered: %+v", s.Registered)
	}
}

func TestBoardsScanUncommittedBoard(t *testing.T) {
	w := newScanWorld(t)
	untracked := w.repo("a")
	writeBoardFile(t, untracked)
	unborn := w.path("b")
	if err := os.MkdirAll(unborn, 0o755); err != nil {
		t.Fatal(err)
	}
	w.git(unborn, "init", "-q")
	s, _, _ := w.scan()
	if len(s.NoBoard) != 2 || !s.NoBoard[0].Uncommitted || s.NoBoard[1].Uncommitted || len(s.Unregistered) != 0 {
		t.Errorf("%+v", s)
	}
}

// A repository git cannot read is warned about; one with no commit or no board is not.
func TestBoardsScanUnreadableRepository(t *testing.T) {
	w := newScanWorld(t)
	w.repo("plain")
	broken := w.path("broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(broken, ".git"), "gitdir: nowhere\n", 0o644)
	unborn := w.path("unborn")
	if err := os.MkdirAll(unborn, 0o755); err != nil {
		t.Fatal(err)
	}
	w.git(unborn, "init", "-q")
	s, _, errOut := w.scan()
	if len(s.NoBoard) != 3 || strings.Count(errOut, "warning") != 1 || !strings.Contains(errOut, broken) {
		t.Errorf("%+v, stderr %q", s, errOut)
	}
}

func TestBoardsScanSubdirectoryBoard(t *testing.T) {
	w := newScanWorld(t)
	repo := w.repo("a")
	sub := filepath.Join(repo, "sub")
	writeBoardFile(t, sub)
	registerAt(t, sub, false)
	s, _, _ := w.scan()
	if len(s.Registered) != 1 || s.Registered[0].Path != sub || len(s.NoBoard)+len(s.Unregistered) != 0 {
		t.Errorf("%+v", s)
	}
}

func TestBoardsScanDepth(t *testing.T) {
	w := newScanWorld(t)
	three, four := w.repo("x/y/three"), w.repo("x/y/z/four")
	if s, _, _ := w.scan(); !slices.Equal(s.found(), []string{three}) {
		t.Errorf("default depth: %v", s.found())
	}
	if s, _, _ := w.scan("--depth", "4"); !slices.Equal(s.found(), []string{three, four}) {
		t.Errorf("--depth 4: %v", s.found())
	}
	if s, _, _ := w.scan(three, "--depth", "0"); !slices.Equal(s.found(), []string{three}) {
		t.Errorf("--depth 0: %v", s.found())
	}
	if out, _, code := w.run("scan", "--depth", "-1"); code != 1 || out != "" {
		t.Errorf("--depth -1: exit %d %q", code, out)
	}
}

func TestBoardsScanSkips(t *testing.T) {
	w := newScanWorld(t)
	trees := w.path("worktrees")
	t.Setenv("BERIMBAU_TREES", trees)
	host := w.repo("host")
	for _, name := range []string{"node_modules/a", "vendor/b", ".hidden/c", "host/.git/d", "worktrees/e"} {
		w.repo(name)
	}
	outside := boards.Real(t.TempDir())
	w.repo(".cache/x")
	w.repo("node_modules/pkg/inner")
	if err := os.MkdirAll(filepath.Join(outside, ".dot", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{
		"link": trees, "current": w.path(".cache/x"), "lib": w.path("node_modules/pkg"), "out": filepath.Join(outside, ".dot"),
	} {
		if err := os.Symlink(to, w.path(link)); err != nil {
			t.Fatal(err)
		}
	}
	if s, _, _ := w.scan(); !slices.Equal(s.found(), []string{host}) {
		t.Errorf("found %v", s.found())
	}
	// A directory given by name is walked whatever it is called.
	if s, _, _ := w.scan("vendor"); !slices.Equal(s.found(), []string{w.path("vendor/b")}) {
		t.Errorf("scan vendor: %v", s.found())
	}
}

func TestBoardsScanSymlinks(t *testing.T) {
	w := newScanWorld(t)
	real := w.repo("real")
	for link, to := range map[string]string{"other": real, "real/up": w.base} {
		if err := os.Symlink(to, w.path(link)); err != nil {
			t.Fatal(err)
		}
	}
	if s, _, _ := w.scan("--depth", "50"); !slices.Equal(s.found(), []string{real}) {
		t.Errorf("found %v", s.found())
	}
}

func TestBoardsScanEmptyAndBad(t *testing.T) {
	w := newScanWorld(t)
	_, raw, _ := w.scan()
	for _, list := range []string{`"registered": []`, `"unregistered": []`, `"no_board": []`} {
		if !strings.Contains(strings.ReplaceAll(raw, `":[`, `": [`), list) {
			t.Errorf("no %s in %s", list, raw)
		}
	}
	write(t, w.path("file"), "x", 0o644)
	for _, bad := range []string{"nowhere", "file"} {
		if out, errOut, code := w.run("scan", bad); code != 1 || out != "" || errOut == "" {
			t.Errorf("scan %s: exit %d %q %q", bad, code, out, errOut)
		}
	}
	if os.Geteuid() == 0 {
		return
	}
	repo, locked := w.repo("a"), w.path("locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	s, _, errOut := w.scan()
	if !slices.Equal(s.found(), []string{repo}) || !strings.Contains(errOut, "warning") || !strings.Contains(errOut, locked) {
		t.Errorf("found %v, stderr %q", s.found(), errOut)
	}
}

func TestBoardsAdd(t *testing.T) {
	w := newScanWorld(t)
	root := w.boardRepo("a")
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := w.run("add", sub, "--json")
	var got struct {
		Name, Path string
		Added      bool
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || got.Name != "a" || got.Path != root || !got.Added {
		t.Fatalf("add: exit %d %q %q", code, out, errOut)
	}
	t.Chdir(sub)
	registry := registryText(t)
	if out, _, code := w.run("add"); code != 0 || out != "already registered a\n" || registryText(t) != registry {
		t.Errorf("add twice: exit %d %q\n%s", code, out, registryText(t))
	}
	registerAt(t, root, true)
	registry = registryText(t)
	if _, _, code := w.run("add", root); code != 0 || registryText(t) != registry || !strings.Contains(registry, "paused = true") {
		t.Errorf("add a paused board: exit %d\n%s", code, registryText(t))
	}
}

func TestBoardsAddRefuses(t *testing.T) {
	w := newScanWorld(t)
	bare := w.repo("bare")
	empty := w.repo("empty")
	if err := os.Mkdir(filepath.Join(empty, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	good := w.boardRepo("good")
	for _, dir := range []string{bare, empty} {
		out, errOut, code := w.run("add", dir)
		if code != 1 || out != "" || !strings.Contains(errOut, "berimbau init") || registryText(t) != "" {
			t.Errorf("add %s: exit %d %q %q", dir, code, out, errOut)
		}
	}
	t.Setenv("BERIMBAU_CONTRACT", "1")
	if out, errOut, code := w.run("add", good); code != 1 || out != "" || !strings.Contains(errOut, "people commands") || registryText(t) != "" {
		t.Errorf("add in an agent: exit %d %q %q", code, out, errOut)
	}
}

func TestBoardsRemoveKeepsFiles(t *testing.T) {
	w := newScanWorld(t)
	root := w.repo("a")
	t.Chdir(root)
	var out, errb bytes.Buffer
	for _, args := range [][]string{{"init", "--runner", "none", "--platform", "local"}, {"boards", "remove", "a"}} {
		if code := cli.Main(args, w.in, &out, &errb, gitrepo.New); code != 0 {
			t.Fatalf("%v: exit %d %s%s", args, code, out.String(), errb.String())
		}
	}
	before := treeOf(t, root)
	for _, args := range [][]string{{"add", root}, {"remove", "a"}} {
		if out, errOut, code := w.run(args...); code != 0 {
			t.Fatalf("%v: exit %d %q %q", args, code, out, errOut)
		}
	}
	sameTree(t, before, treeOf(t, root))
	if strings.Contains(registryText(t), root) {
		t.Errorf("still registered:\n%s", registryText(t))
	}
}

func TestBoardsScanFlagsRefused(t *testing.T) {
	w := newScanWorld(t)
	w.boardRepo("a")
	for _, args := range [][]string{{"-i"}, {"add", "a", "--depth", "1"}, {"scan", "-i", "--json"}, {"scan", "-i"}} {
		if out, errOut, code := w.run(args...); code != 1 || out != "" || errOut == "" || registryText(t) != "" {
			t.Errorf("boards %v: exit %d %q %q", args, code, out, errOut)
		}
	}
}

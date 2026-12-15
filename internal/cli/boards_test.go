package cli_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
)

// registry is the boards.toml beside the test's config.
func registry(t *testing.T) *boards.Registry {
	t.Helper()
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	r, err := boards.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// another is a second git repository, which becomes the working directory.
func another(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, root: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	t.Chdir(r.root)
	r.waitAtCleanup()
	return r
}

// two is two repositories with a board and one card each. The first is root of the
// returned slice.
func two(t *testing.T) []*repo {
	t.Helper()
	a := newRepo(t)
	a.ok("init", "--runner", "none")
	a.publish()
	a.ok("add", "--no-take", "card in a")
	b := another(t)
	b.ok("init", "--runner", "none")
	b.publish()
	b.ok("add", "--no-take", "card in b")
	return []*repo{a, b}
}

func paths(r *boards.Registry) (out []string) {
	for _, b := range r.Boards {
		out = append(out, b.Path)
	}
	return out
}

func TestInitRegistersTheBoard(t *testing.T) {
	r := newRepo(t)
	out := r.ok("init", "--runner", "none")
	got := paths(registry(t))
	if len(got) != 1 || got[0] != r.root {
		t.Fatalf("registry %v, want [%s]", got, r.root)
	}
	if !strings.Contains(out, "registered "+r.root+" in ") {
		t.Fatalf("init said:\n%s", out)
	}
}

func TestInitTwoProjectsTwoEntries(t *testing.T) {
	rs := two(t)
	got := paths(registry(t))
	if len(got) != 2 || got[0] != rs[0].root || got[1] != rs[1].root {
		t.Fatalf("registry %v", got)
	}
}

func TestInitAgainRegistersOnce(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	_, errOut, code := r.run("init", "--runner", "none")
	if code != 1 || !strings.Contains(errOut, "already has") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if n := len(registry(t).Boards); n != 1 {
		t.Fatalf("%d entries", n)
	}
}

func TestInitExistingEntryNotDuplicated(t *testing.T) {
	r := newRepo(t)
	file, _ := boards.DefaultPath()
	write(t, file, "[[board]]\npath = "+`"`+r.root+`"`+"\n", 0o644)
	out := r.ok("init", "--runner", "none")
	if n := len(registry(t).Boards); n != 1 {
		t.Fatalf("%d entries", n)
	}
	if !strings.Contains(out, "already registered") {
		t.Fatalf("init said:\n%s", out)
	}
}

// noIdentity gives the test a config with no identity, and a gh that logs its calls.
func noIdentity(t *testing.T, gh string) (cfg, log string) {
	t.Helper()
	cfg = os.Getenv("BERIMBAU_CONFIG")
	write(t, cfg, "machine = \"laptop\"\n", 0o644)
	log = filepath.Join(t.TempDir(), "gh.log")
	if gh == "" {
		fakeGH(t, "")
	} else {
		fakeGH(t, strings.ReplaceAll(gh, "@LOG@", log))
	}
	return cfg, log
}

func TestIdentityFromGh(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	cfg, log := noIdentity(t, "echo \"$@\" >> @LOG@\necho ana\n")
	r.ok("status")
	data, _ := os.ReadFile(cfg)
	if !strings.Contains(string(data), `identity = "github:ana"`) {
		t.Fatalf("config:\n%s", data)
	}
	calls, _ := os.ReadFile(log)
	if string(calls) != "api user --jq .login\n" {
		t.Fatalf("gh calls: %q", calls)
	}
	r.ok("status")
	if again, _ := os.ReadFile(log); string(again) != string(calls) {
		t.Fatalf("second status called gh: %q", again)
	}
}

func TestIdentityWithoutGh(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	cfg, _ := noIdentity(t, "")
	_, errOut, code := r.run("status")
	if code != 1 || !strings.Contains(errOut, `add identity = "github:<login>"`) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "machine = \"laptop\"\n" {
		t.Fatalf("config changed:\n%s", data)
	}
}

func TestIdentityGhFails(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	cfg, _ := noIdentity(t, "exit 1\n")
	_, errOut, code := r.run("status")
	if code != 1 || !strings.Contains(errOut, `add identity = "github:<login>"`) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if data, _ := os.ReadFile(cfg); string(data) != "machine = \"laptop\"\n" {
		t.Fatalf("config changed:\n%s", data)
	}
}

func TestIdentityConfigHasOneNoGhCall(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	log := filepath.Join(t.TempDir(), "gh.log")
	fakeGH(t, "echo called >> "+log+"\necho bob\n")
	r.ok("status")
	if _, err := os.Stat(log); err == nil {
		t.Fatal("gh was called")
	}
}

type allStatus struct {
	Boards []struct {
		Path    string
		Missing bool
		Error   string
		Cards   []struct{ ID, Title string }
	}
}

func statusAll(t *testing.T, r *repo, args ...string) allStatus {
	t.Helper()
	var s allStatus
	out := r.ok(append([]string{"status", "--all", "--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return s
}

func TestStatusAllTwoBoards(t *testing.T) {
	rs := two(t)
	out := rs[0].ok("status", "--all")
	for i, want := range []string{"card in a", "card in b"} {
		path := rs[i].root
		at := strings.Index(out, path+"\n")
		if at < 0 || !strings.Contains(out[at:], want) {
			t.Fatalf("%s lacks %q:\n%s", path, want, out)
		}
	}
	if strings.Index(out, rs[0].root) > strings.Index(out, rs[1].root) || strings.Index(out, "card in b") < strings.Index(out, rs[1].root) {
		t.Fatalf("order:\n%s", out)
	}
	s := statusAll(t, rs[0])
	if len(s.Boards) != 2 || s.Boards[0].Path != rs[0].root || s.Boards[1].Path != rs[1].root ||
		len(s.Boards[0].Cards) != 1 || len(s.Boards[1].Cards) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestStatusAllMissingDoesNotHideOthers(t *testing.T) {
	rs := two(t)
	if err := os.RemoveAll(filepath.Join(rs[0].root, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	out := rs[1].ok("status", "--all")
	if !strings.Contains(out, rs[0].root+": missing") || !strings.Contains(out, "card in b") {
		t.Fatalf("output:\n%s", out)
	}
	s := statusAll(t, rs[1])
	if !s.Boards[0].Missing || len(s.Boards[1].Cards) != 1 {
		t.Fatalf("%+v", s)
	}
}

func TestStatusAllBrokenBoardDoesNotHideOthers(t *testing.T) {
	rs := two(t)
	write(t, filepath.Join(rs[1].root, ".berimbau", "board.toml"), "this is = = not toml\n", 0o644)
	out, _, code := rs[0].run("status", "--all")
	if code != 1 || !strings.Contains(out, rs[1].root+": error:") || !strings.Contains(out, "card in a") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestStatusAllEmptyRegistry(t *testing.T) {
	r := newRepo(t)
	if out := r.ok("status", "--all"); !strings.Contains(out, "no boards registered") {
		t.Fatalf("output:\n%s", out)
	}
	var v struct{ Boards []any }
	if err := json.Unmarshal([]byte(r.ok("status", "--all", "--json")), &v); err != nil || v.Boards == nil || len(v.Boards) != 0 {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestStatusAllMine(t *testing.T) {
	rs := two(t)
	rs[1].ok("take", firstCard(t, rs[1]))
	s := statusAll(t, rs[0], "--mine")
	if len(s.Boards[0].Cards) != 0 || len(s.Boards[1].Cards) != 1 {
		t.Fatalf("%+v", s)
	}
}

func firstCard(t *testing.T, r *repo) string {
	t.Helper()
	var v struct{ Cards []struct{ ID string } }
	if err := json.Unmarshal([]byte(r.ok("status", "--json")), &v); err != nil || len(v.Cards) == 0 {
		t.Fatalf("%v %+v", err, v)
	}
	return v.Cards[0].ID
}

func TestInboxAllTwoBoards(t *testing.T) {
	rs := two(t)
	out := rs[0].ok("inbox", "--all")
	for _, r := range rs {
		at := strings.Index(out, r.root+"\n")
		if at < 0 || !strings.Contains(out[at:], "needs_take") {
			t.Fatalf("%s has no item:\n%s", r.root, out)
		}
	}
	var v struct {
		Boards []struct {
			Path  string
			Items []struct{ Kind string }
		}
	}
	if err := json.Unmarshal([]byte(rs[0].ok("inbox", "--all", "--json")), &v); err != nil || len(v.Boards) != 2 ||
		len(v.Boards[0].Items) != 1 || len(v.Boards[1].Items) != 1 {
		t.Fatalf("%v %+v", err, v)
	}
}

func TestInboxAllMissing(t *testing.T) {
	rs := two(t)
	os.RemoveAll(filepath.Join(rs[0].root, ".berimbau"))
	out := rs[1].ok("inbox", "--all")
	if !strings.Contains(out, rs[0].root+": missing") || !strings.Contains(out, "needs_take") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestAllRejectsInteractiveAndArgs(t *testing.T) {
	r := newRepo(t)
	for _, args := range [][]string{{"inbox", "-i", "--all"}, {"status", "--all", "x"}} {
		_, errOut, code := r.run(args...)
		if code != 1 || !strings.Contains(errOut, "usage") {
			t.Errorf("%v: exit %d: %s", args, code, errOut)
		}
	}
}

func TestAllBadBoardsFile(t *testing.T) {
	r := newRepo(t)
	file, _ := boards.DefaultPath()
	write(t, file, "[[board]]\npath = \"/p\"\ncolour = 1\n", 0o644)
	_, errOut, code := r.run("status", "--all")
	if code != 1 || !strings.Contains(errOut, file) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestHelpMentionsAll(t *testing.T) {
	r := newRepo(t)
	for _, c := range []string{"status", "inbox"} {
		if out := r.ok(c, "--help"); !strings.Contains(out, "--all") {
			t.Errorf("%s --help lacks --all", c)
		}
	}
	if out := r.ok("init", "--help"); !strings.Contains(out, "boards.toml") {
		t.Error("init --help lacks boards.toml")
	}
}

func TestBoardsRemoveByDotNameAndPath(t *testing.T) {
	rs := two(t)
	c := another(t)
	c.ok("init", "--runner", "none")
	// The working directory is c, which is registered last.
	for _, step := range []struct {
		arg  string
		name string
		left []string
	}{
		{".", filepath.Base(c.root), []string{rs[0].root, rs[1].root}},
		{filepath.Base(rs[1].root), filepath.Base(rs[1].root), []string{rs[0].root}},
		{rs[0].root, filepath.Base(rs[0].root), nil},
	} {
		if out := c.ok("boards", "remove", step.arg); out != "removed "+step.name+"\n" {
			t.Fatalf("remove %s said %q", step.arg, out)
		}
		if got := paths(registry(t)); !reflect.DeepEqual(got, step.left) {
			t.Fatalf("after remove %s: %v, want %v", step.arg, got, step.left)
		}
	}
}

func TestBoardsRemoveTwice(t *testing.T) {
	rs := two(t)
	name := filepath.Base(rs[1].root)
	rs[1].ok("boards", "remove", name)
	file := boardsFile(t)
	if out, errOut, code := rs[1].run("boards", "remove", name); code != 0 || out != name+" is not registered\n" || errOut != "" {
		t.Fatalf("second: exit %d, %q, %q", code, out, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
}

func TestBoardsRemoveUnregisteredDot(t *testing.T) {
	r := newRepo(t)
	register(t, boards.Board{Path: filepath.Join(t.TempDir(), "other")})
	file := boardsFile(t)
	out, errOut, code := r.run("boards", "remove", ".")
	if want := filepath.Base(r.root) + " is not registered\n"; code != 0 || out != want {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
}

func TestBoardsRemoveAmbiguousName(t *testing.T) {
	r := newRepo(t)
	one, two := filepath.Join(t.TempDir(), "app"), filepath.Join(t.TempDir(), "app")
	register(t, boards.Board{Path: one}, boards.Board{Path: two})
	file := boardsFile(t)
	_, errOut, code := r.run("boards", "remove", "app")
	if code != 1 || !strings.Contains(errOut, one) || !strings.Contains(errOut, two) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
}

func TestBoardsRemoveRefusesRunningCard(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	release := filepath.Join(t.TempDir(), "go")
	_, id := agentBoard(t, r, "while [ ! -f '"+release+"' ]; do sleep 0.1; done")
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	passUntil(t, r, id, "running")
	file := boardsFile(t)
	_, errOut, code := r.run("boards", "remove", ".")
	if code != 1 || !strings.Contains(errOut, "card "+id+" is running") || !strings.Contains(errOut, "berimbau stop "+id) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
	r.ok("stop", id)
	if out := r.ok("boards", "remove", "."); out != "removed "+filepath.Base(r.root)+"\n" {
		t.Fatalf("after stop: %q", out)
	}
}

func TestBoardsRemoveMissingBoard(t *testing.T) {
	r := newRepo(t)
	gone := filepath.Join(t.TempDir(), "gone")
	register(t, boards.Board{Path: gone}, boards.Board{Path: r.root})
	if out, errOut, code := r.run("boards", "remove", "gone"); code != 0 || out != "removed gone\n" {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
	if got := paths(registry(t)); !reflect.DeepEqual(got, []string{r.root}) {
		t.Fatalf("%v", got)
	}
}

func TestBoardsRemoveUnreadableBoardRefuses(t *testing.T) {
	r := activeBoard(t)
	write(t, filepath.Join(r.root, ".berimbau", "board.toml"), "not toml [", 0o644)
	file := boardsFile(t)
	_, errOut, code := r.run("boards", "remove", ".")
	if code != 1 || !strings.Contains(errOut, "cannot tell whether a card is running") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
}

func TestBoardsRemoveInsideContract(t *testing.T) {
	r := activeBoard(t)
	file := boardsFile(t)
	t.Setenv("BERIMBAU_CONTRACT", "1")
	_, errOut, code := r.run("boards", "remove", ".")
	if code != 1 || !strings.Contains(errOut, "people commands cannot run inside an agent or a check") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if boardsFile(t) != file {
		t.Fatalf("the file changed:\n%s", boardsFile(t))
	}
}

// The usage error is the one pause has: exit 1.
func TestBoardsRemoveMissingArgument(t *testing.T) {
	r := activeBoard(t)
	_, errOut, code := r.run("boards", "remove")
	if code != 1 || !strings.Contains(errOut, "missing <board>") || !strings.Contains(errOut, "usage: berimbau boards [pause|resume|remove <board>]") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestBoardsRemoveJSON(t *testing.T) {
	r := activeBoard(t)
	for _, want := range []bool{true, false} {
		var got struct {
			Name, Path string
			Removed    bool
		}
		if err := json.Unmarshal([]byte(r.ok("boards", "remove", ".", "--json")), &got); err != nil ||
			got.Removed != want || got.Name != filepath.Base(r.root) {
			t.Fatalf("want removed %v: %+v %v", want, got, err)
		}
		if want && got.Path != r.root {
			t.Fatalf("path %q", got.Path)
		}
	}
}

func TestSurfaceListsBoardsActions(t *testing.T) {
	got := map[string]bool{}
	for _, l := range cli.Surface() {
		got[l] = true
	}
	for _, want := range []string{"boards remove", "boards remove --json", "boards pause", "boards resume --json"} {
		if !got[want] {
			t.Errorf("the surface lacks %q", want)
		}
	}
}

// treeHash is a hash of every path and content under dir.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintln(h, p)
		if d.Type().IsRegular() {
			data, err := os.ReadFile(p)
			h.Write(data)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestBoardsRemoveLeavesProjectAlone(t *testing.T) {
	r := activeBoard(t)
	r.ok("add", "--no-take", "a card")
	before := treeHash(t, r.root)
	r.ok("boards", "remove", ".")
	if after := treeHash(t, r.root); after != before {
		t.Fatal("the project changed")
	}
	if got := paths(registry(t)); len(got) != 0 {
		t.Fatalf("still registered: %v", got)
	}
}

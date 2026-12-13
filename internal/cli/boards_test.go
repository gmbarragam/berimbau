package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/boards"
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
	return r
}

// two is two repositories with a board and one card each. The first is root of the
// returned slice.
func two(t *testing.T) []*repo {
	t.Helper()
	a := newRepo(t)
	a.ok("init", "--runner", "none")
	a.ok("add", "--no-take", "card in a")
	b := another(t)
	b.ok("init", "--runner", "none")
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
	rs[1].git("add", "-A")
	rs[1].git("commit", "-q", "-m", "board")
	rs[1].ok("update", "--yes")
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

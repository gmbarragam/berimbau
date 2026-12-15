package boards_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/boards"
)

func writeFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "boards.toml")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func paths(r *boards.Registry) []string {
	var out []string
	for _, b := range r.Boards {
		out = append(out, b.Path)
	}
	return out
}

func TestLoadMissingFileIsEmpty(t *testing.T) {
	r, err := boards.Load(filepath.Join(t.TempDir(), "boards.toml"))
	if err != nil || len(r.Boards) != 0 {
		t.Fatalf("got %+v, %v", r, err)
	}
}

func TestPausedRoundTrips(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/a\"\nconfig = \"/c.toml\"\nmax_wip = 2\npaused = true\n\n[[board]]\npath = \"/b\"\n")
	want := []boards.Board{{Path: "/a", Config: "/c.toml", MaxWIP: 2, Paused: true}, {Path: "/b"}}
	for _, load := range []func(string) (*boards.Registry, error){boards.Load, boards.LoadReal} {
		r, err := load(p)
		if err != nil || !reflect.DeepEqual(r.Boards, want) {
			t.Fatalf("got %+v, %v", r, err)
		}
	}
	r, _ := boards.Load(p)
	if added, err := r.Add("/a"); added || err != nil || !r.Boards[0].Paused {
		t.Fatalf("Add lost the pause: %v %v %+v", added, err, r.Boards[0])
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if strings.Count(string(data), "paused") != 1 || !strings.Contains(string(data), "paused = true\n") {
		t.Fatalf("saved:\n%s", data)
	}
	if again, err := boards.Load(p); err != nil || !reflect.DeepEqual(again.Boards, want) {
		t.Fatalf("reloaded %+v, %v", again, err)
	}
}

func TestSetPausedIsIdempotent(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/a\"\n")
	save := func(paused bool) (bool, string) {
		t.Helper()
		r, err := boards.Load(p)
		if err != nil {
			t.Fatal(err)
		}
		changed := r.SetPaused("/a", paused)
		if err := r.Save(); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(p)
		return changed, string(data)
	}
	if changed, _ := save(false); changed {
		t.Error("resume of an active board changed it")
	}
	first, one := save(true)
	second, two := save(true)
	if !first || second || one != two {
		t.Errorf("changed %v then %v; files:\n%s\n%s", first, second, one, two)
	}
}

func TestSetPausedCoversSymlinkDuplicates(t *testing.T) {
	root, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	r := &boards.Registry{Boards: []boards.Board{{Path: link}, {Path: "/other"}, {Path: root}}}
	if !r.SetPaused(root, true) || !r.Boards[0].Paused || r.Boards[1].Paused || !r.Boards[2].Paused {
		t.Fatalf("%+v", r.Boards)
	}
}

func TestRemoveDropsOneBoard(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/a\"\n\n[[board]]\npath = \"/b\"\nconfig = \"/c.toml\"\nmax_wip = 2\npaused = true\n")
	r, err := boards.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Remove("/a") {
		t.Fatal("Remove of a registered board said false")
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	again, err := boards.Load(p)
	want := []boards.Board{{Path: "/b", Config: "/c.toml", MaxWIP: 2, Paused: true}}
	if err != nil || !reflect.DeepEqual(again.Boards, want) {
		t.Fatalf("reloaded %+v, %v", again, err)
	}
}

func TestRemoveUnknownIsNoop(t *testing.T) {
	r := &boards.Registry{Boards: []boards.Board{{Path: "/a"}, {Path: "/b", Paused: true}}}
	before := append([]boards.Board(nil), r.Boards...)
	if r.Remove("/nope") || !reflect.DeepEqual(r.Boards, before) {
		t.Fatalf("%+v", r.Boards)
	}
}

func TestRemoveEmptyRegistry(t *testing.T) {
	if (&boards.Registry{}).Remove("/a") {
		t.Fatal("an empty registry removed something")
	}
}

func TestRemoveDropsSymlinkDuplicates(t *testing.T) {
	p, l := linked(t)
	for _, by := range []string{p, l} {
		r := &boards.Registry{Boards: []boards.Board{{Path: "/other"}, {Path: p}, {Path: l}}}
		if !r.Remove(by) || len(r.Boards) != 1 || r.Boards[0].Path != "/other" {
			t.Fatalf("by %s: %+v", by, r.Boards)
		}
	}
}

func TestNameAndLookup(t *testing.T) {
	dir := boards.Real(t.TempDir())
	mk := func(rel string) boards.Board {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return boards.Board{Path: p}
	}
	shop, one, two := mk("shop"), mk("1/app"), mk("2/app")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(shop.Path, link); err != nil {
		t.Fatal(err)
	}
	r := &boards.Registry{Boards: []boards.Board{shop, one, two}}
	for b, want := range map[boards.Board]string{shop: "shop", one: one.Path, two: two.Path} {
		if got := r.Name(b); got != want {
			t.Errorf("Name(%s) = %q, want %q", b.Path, got, want)
		}
	}
	t.Chdir(dir)
	for _, arg := range []string{"shop", shop.Path, "./shop", link, "./link", "link", shop.Path + "/"} {
		if b, err := r.Lookup(arg); err != nil || b != shop {
			t.Errorf("Lookup(%q) = %+v, %v", arg, b, err)
		}
	}
	if b, err := r.Lookup(two.Path); err != nil || b != two {
		t.Errorf("Lookup(%q) = %+v, %v", two.Path, b, err)
	}
	if _, err := r.Lookup("app"); err == nil || !strings.Contains(err.Error(), one.Path) || !strings.Contains(err.Error(), two.Path) {
		t.Errorf("a shared name: %v", err)
	}
	for _, arg := range []string{"nope", "", "./nope", "..", "."} {
		if _, err := r.Lookup(arg); err == nil || !strings.Contains(err.Error(), "berimbau boards") {
			t.Errorf("Lookup(%q): %v", arg, err)
		}
	}
	t.Chdir(shop.Path)
	if b, err := r.Lookup("."); err != nil || b != shop {
		t.Errorf("Lookup(.) = %+v, %v", b, err)
	}
	if _, err := (&boards.Registry{}).Lookup("shop"); err == nil {
		t.Error("an empty registry found a board")
	}
}

func TestAddTwiceIsOneEntry(t *testing.T) {
	p := filepath.Join(t.TempDir(), "boards.toml")
	r, _ := boards.Load(p)
	if added, err := r.Add("/p"); !added || err != nil {
		t.Fatalf("first add: %v %v", added, err)
	}
	if added, err := r.Add("/p"); added || err != nil {
		t.Fatalf("second add: %v %v", added, err)
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	if n := strings.Count(string(data), "[[board]]"); n != 1 {
		t.Fatalf("%d tables:\n%s", n, data)
	}
}

func TestAddCleansPaths(t *testing.T) {
	r, _ := boards.Load(filepath.Join(t.TempDir(), "boards.toml"))
	r.Add("/p/../p/")
	r.Add("/p//")
	if got := paths(r); !reflect.DeepEqual(got, []string{"/p"}) {
		t.Fatalf("got %v", got)
	}
	wd, _ := os.Getwd()
	r.Add("rel")
	if got := r.Boards[1].Path; got != filepath.Join(wd, "rel") {
		t.Fatalf("relative became %q", got)
	}
}

func TestAddKeepsMaxWIP(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/p\"\nmax_wip = 2\n")
	r, err := boards.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if added, _ := r.Add("/p"); added {
		t.Fatal("added twice")
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := boards.Load(p)
	if err != nil || back.Boards[0].MaxWIP != 2 {
		t.Fatalf("got %+v, %v", back, err)
	}
}

func TestConfigKeyRoundTrips(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/p\"\nconfig = \"/x/c.toml\"\n\n[[board]]\npath = \"/q\"\n")
	r, err := boards.Load(p)
	if err != nil || r.Boards[0].Config != "/x/c.toml" || r.Boards[1].Config != "" {
		t.Fatalf("got %+v, %v", r, err)
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := boards.Load(p)
	if err != nil || !reflect.DeepEqual(back.Boards, r.Boards) {
		t.Fatalf("got %+v, %v; saved %+v", back, err, r.Boards)
	}
	data, _ := os.ReadFile(p)
	if n := strings.Count(string(data), "\nconfig = "); n != 1 {
		t.Fatalf("%d config keys:\n%s", n, data)
	}
}

func TestConfigMustBeAbsoluteAndClean(t *testing.T) {
	for _, c := range []string{"rel.toml", "/a/../b"} {
		p := writeFile(t, "[[board]]\npath = \"/p\"\nconfig = \""+c+"\"\n")
		_, err := boards.Load(p)
		if err == nil || !strings.Contains(err.Error(), `"/p"`) {
			t.Errorf("config %q: error %v does not name the board", c, err)
		}
	}
}

func TestAddKeepsConfig(t *testing.T) {
	p := writeFile(t, "[[board]]\npath = \"/p\"\nconfig = \"/x/c.toml\"\nmax_wip = 2\n")
	r, err := boards.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if added, _ := r.Add("/p"); added {
		t.Fatal("added twice")
	}
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	back, err := boards.Load(p)
	if err != nil || back.Boards[0].Config != "/x/c.toml" || back.Boards[0].MaxWIP != 2 {
		t.Fatalf("got %+v, %v", back, err)
	}
}

func TestLoadRejects(t *testing.T) {
	for name, text := range map[string]string{
		"unknown key": "[[board]]\npath = \"/p\"\ncolour = 1\n",
		"relative":    "[[board]]\npath = \"p\"\n",
		"unclean":     "[[board]]\npath = \"/p/../q\"\n",
		"duplicate":   "[[board]]\npath = \"/p\"\n[[board]]\npath = \"/p\"\n",
		"max_wip 0":   "[[board]]\npath = \"/p\"\nmax_wip = 0\n",
	} {
		p := writeFile(t, text)
		_, err := boards.Load(p)
		if err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: error %v does not name the file", name, err)
		}
	}
}

func TestSaveCreatesDirAndReplacesAtomically(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "dir")
	p := filepath.Join(dir, "boards.toml")
	r, _ := boards.Load(p)
	r.Add("/a")
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	r.Add("/b")
	if err := r.Save(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("left %s", e.Name())
		}
	}
	back, err := boards.Load(p)
	if err != nil || !reflect.DeepEqual(back.Boards, r.Boards) {
		t.Fatalf("got %+v, %v; saved %+v", back, err, r.Boards)
	}
}

// linked is a directory p and a symlink l to it, both under one temp dir.
func linked(t *testing.T) (p, l string) {
	t.Helper()
	dir := t.TempDir()
	p, l = filepath.Join(dir, "p"), filepath.Join(dir, "l")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p, l); err != nil {
		t.Fatal(err)
	}
	return p, l
}

func TestRealResolvesSymlink(t *testing.T) {
	p, l := linked(t)
	want, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	if boards.Real(l) != boards.Real(p) || boards.Real(l) != want {
		t.Fatalf("Real(l) = %q, Real(p) = %q, want %q", boards.Real(l), boards.Real(p), want)
	}
}

func TestRealMissingPathFallsBackToAbs(t *testing.T) {
	if got := boards.Real("/no/such/dir"); got != "/no/such/dir" {
		t.Fatalf("got %q", got)
	}
	wd, _ := os.Getwd()
	if got := boards.Real("no-such-rel"); got != filepath.Join(wd, "no-such-rel") {
		t.Fatalf("got %q", got)
	}
}

func TestAddSymlinkAndTargetIsOneEntry(t *testing.T) {
	p, l := linked(t)
	r, _ := boards.Load(filepath.Join(t.TempDir(), "boards.toml"))
	if added, err := r.Add(p); !added || err != nil {
		t.Fatalf("first add: %v %v", added, err)
	}
	if added, err := r.Add(l); added || err != nil {
		t.Fatalf("second add: %v %v", added, err)
	}
	if len(r.Boards) != 1 {
		t.Fatalf("got %v", paths(r))
	}
}

func TestLoadRealDedupes(t *testing.T) {
	p, l := linked(t)
	real := boards.Real(p)
	r, err := boards.LoadReal(writeFile(t, "[[board]]\npath = \""+p+"\"\nmax_wip = 2\n\n[[board]]\npath = \""+l+"\"\n"))
	if err != nil || len(r.Boards) != 1 || r.Boards[0].Path != real || r.Boards[0].MaxWIP != 2 {
		t.Fatalf("got %+v, %v", r, err)
	}
	r, err = boards.LoadReal(writeFile(t, "[[board]]\npath = \""+l+"\"\n\n[[board]]\npath = \""+p+"\"\nmax_wip = 2\n"))
	if err != nil || len(r.Boards) != 1 || r.Boards[0].Path != real || r.Boards[0].MaxWIP != 0 {
		t.Fatalf("reversed: got %+v, %v", r, err)
	}
}

func TestLoadRealKeepsOrderAndDistinct(t *testing.T) {
	var want []string
	text := ""
	for _, n := range []string{"c", "a", "b"} {
		d := filepath.Join(t.TempDir(), n)
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		want = append(want, boards.Real(d))
		text += "[[board]]\npath = \"" + d + "\"\n"
	}
	r, err := boards.LoadReal(writeFile(t, text))
	if err != nil || !reflect.DeepEqual(paths(r), want) {
		t.Fatalf("got %v, %v; want %v", paths(r), err, want)
	}
}

func TestLoadRealMissingFileIsEmpty(t *testing.T) {
	r, err := boards.LoadReal(filepath.Join(t.TempDir(), "boards.toml"))
	if err != nil || len(r.Boards) != 0 {
		t.Fatalf("got %+v, %v", r, err)
	}
}

func TestLoadRealStillRejectsRelativePath(t *testing.T) {
	if _, err := boards.LoadReal(writeFile(t, "[[board]]\npath = \"rel\"\n")); err == nil {
		t.Fatal("a relative path loaded")
	}
}

func TestFind(t *testing.T) {
	p, l := linked(t)
	r := &boards.Registry{Boards: []boards.Board{{Path: boards.Real(p), MaxWIP: 3}}}
	if b, ok := r.Find(l); !ok || b.MaxWIP != 3 {
		t.Fatalf("got %+v, %v", b, ok)
	}
	if _, ok := r.Find(filepath.Join(t.TempDir(), "other")); ok {
		t.Fatal("found an unknown path")
	}
}

func TestDefaultPathFollowsBERIMBAUConfig(t *testing.T) {
	t.Setenv("BERIMBAU_CONFIG", "/x/y/config.toml")
	got, err := boards.DefaultPath()
	if err != nil || got != "/x/y/boards.toml" {
		t.Fatalf("got %q, %v", got, err)
	}
}

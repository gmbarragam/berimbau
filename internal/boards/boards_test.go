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

func TestRemove(t *testing.T) {
	r, _ := boards.Load(filepath.Join(t.TempDir(), "boards.toml"))
	r.Add("/a")
	r.Add("/b")
	r.Add("/c")
	if !r.Remove("/b/") {
		t.Fatal("not removed")
	}
	if r.Remove("/nope") {
		t.Fatal("removed an unknown path")
	}
	if got := paths(r); !reflect.DeepEqual(got, []string{"/a", "/c"}) {
		t.Fatalf("got %v", got)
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

func TestDefaultPathFollowsBERIMBAUConfig(t *testing.T) {
	t.Setenv("BERIMBAU_CONFIG", "/x/y/config.toml")
	got, err := boards.DefaultPath()
	if err != nil || got != "/x/y/boards.toml" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestPackageAddAndRemoveOnlySaveChanges(t *testing.T) {
	p := filepath.Join(t.TempDir(), "boards.toml")
	if err := boards.Remove(p, "/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err == nil {
		t.Fatal("Remove wrote a file for nothing")
	}
	if err := boards.Add(p, "/a"); err != nil {
		t.Fatal(err)
	}
	if err := boards.Remove(p, "/a"); err != nil {
		t.Fatal(err)
	}
	r, _ := boards.Load(p)
	if len(r.Boards) != 0 {
		t.Fatalf("got %v", r.Boards)
	}
}

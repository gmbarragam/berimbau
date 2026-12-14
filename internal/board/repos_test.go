package board

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// reposBoard loads a one-step board with the given workspace line and [repos] body.
func reposBoard(t *testing.T, workspace, repos string) (*Board, error) {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	text := workspace + "\n" + repos + "\n[[step]]\nid = \"work\"\n"
	for name, data := range map[string]string{"board.toml": text, "ws": "#!/bin/sh\n"} {
		if err := os.WriteFile(filepath.Join(root, ".berimbau", name), []byte(data), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return Load(root)
}

const withWorkspace = `workspace = ".berimbau/ws"`

func TestReposLoad(t *testing.T) {
	b, err := reposBoard(t, withWorkspace, `[repos]
default = "app"
app  = { test = "go test ./..." }
core = { remote = "git@host:x/core.git", test = "make test" }
web  = { remote = "git@host:x/web.git", test = "npm test" }`)
	if err != nil {
		t.Fatal(err)
	}
	want := Repos{Default: "app", ByName: map[string]Repo{
		"app":  {Test: "go test ./..."},
		"core": {Remote: "git@host:x/core.git", Test: "make test"},
		"web":  {Remote: "git@host:x/web.git", Test: "npm test"},
	}}
	if !reflect.DeepEqual(b.Repos, want) {
		t.Fatalf("Repos = %+v, want %+v", b.Repos, want)
	}
	if n, r, ok := b.Repo(""); !ok || n != "app" || r.Test != "go test ./..." {
		t.Fatalf(`Repo("") = %q %+v %v`, n, r, ok)
	}
	if _, _, ok := b.Repo("nope"); ok {
		t.Fatal(`Repo("nope") is ok`)
	}
}

func TestReposRefused(t *testing.T) {
	for name, tc := range map[string]struct{ repos, want string }{
		"no default":      {`app = {}`, "needs default"},
		"unknown default": {"default = \"x\"\napp = {}", `default "x" is not an entry`},
		"empty":           {``, "needs default"},
		"two hubs":        {"default = \"a\"\na = {}\nb = {}", "a, b: only one entry"},
		"no test":         {"default = \"a\"\na = {remote = \"u\"}", `"a": an entry with a remote needs test`},
		"bad name":        {"default = \"A\"\nA = {}", `"A": name must match`},
		"dash remote":     {"default = \"a\"\na = {remote = \"-x\", test = \"t\"}", `"a": remote must not start with -`},
		"two-line test":   {"default = \"a\"\na = {test = \"x\\ny\"}", `"a": test must be one line`},
		"two-line remote": {"default = \"a\"\na = {remote = \"x\\ny\", test = \"t\"}", `"a": remote must be one line`},
		"unknown key":     {"default = \"a\"\na = {branch = \"x\"}", `unknown key "repos.a.branch"`},
		"not a table":     {"default = \"a\"\na = 3", `[repos] "a"`},
	} {
		_, err := reposBoard(t, withWorkspace, "[repos]\n"+tc.repos)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want %q", name, err, tc.want)
		}
	}
	_, err := reposBoard(t, "", "[repos]\ndefault = \"a\"\na = {}")
	if err == nil || !strings.Contains(err.Error(), "needs workspace") {
		t.Errorf("no workspace: error %v", err)
	}
}

func TestNoReposUnchanged(t *testing.T) {
	b, err := reposBoard(t, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.Repos, Repos{}) {
		t.Fatalf("Repos = %+v", b.Repos)
	}
	if n, r, ok := b.Repo(""); !ok || n != "" || r != (Repo{}) {
		t.Fatalf(`Repo("") = %q %+v %v`, n, r, ok)
	}
	if _, _, ok := b.Repo("x"); ok {
		t.Fatal(`Repo("x") is ok without [repos]`)
	}
}

func TestParseReadsRepos(t *testing.T) {
	b, err := Parse([]byte("[repos]\ndefault = \"a\"\na = {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n, _, ok := b.Repo(""); !ok || n != "a" {
		t.Fatalf("Repo = %q %v", n, ok)
	}
}

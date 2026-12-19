package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// p builds a package of module m from its directory and the directories it imports.
func p(dir string, imports ...string) pkg {
	out := pkg{Dir: dir, ImportPath: full(dir)[0]}
	out.Module.Path = "m"
	out.Imports = full(imports...)
	return out
}

func full(dirs ...string) []string {
	var out []string
	for _, d := range dirs {
		if d == "." {
			out = append(out, "m")
		} else {
			out = append(out, "m/"+d)
		}
	}
	return out
}

func TestAffected(t *testing.T) {
	inTest, inXTest := p("intest"), p("inxtest")
	inTest.TestImports = full("internal/state")
	inXTest.XTestImports = full("internal/state")
	// Importers first, as go list sorts them, so one pass over the list is not enough.
	chain := []pkg{
		p("internal/cli", "internal/report"), p("internal/report", "internal/state"),
		p("internal/state"), p("other"),
	}
	for _, c := range []struct {
		name             string
		pkgs             []pkg
		files            []string
		want, unmatched_ []string
	}{
		{name: "no files", pkgs: chain},
		{name: "a leaf", pkgs: chain, files: []string{"other/a.go"}, want: []string{"other"}},
		{name: "transitive", pkgs: chain, files: []string{"internal/state/a.go"},
			want: []string{"internal/cli", "internal/report", "internal/state"}},
		{name: "test imports do not go on",
			pkgs:  []pkg{p("internal/state"), inTest, inXTest, p("user", "intest", "inxtest")},
			files: []string{"internal/state/a.go"},
			want:  []string{"internal/state", "intest", "inxtest"}},
		{name: "a diamond",
			pkgs: []pkg{
				p("top", "right", "left"), p("right", "base"), p("left", "base"), p("base"),
			},
			files: []string{"base/a.go", "base/b.go"},
			want:  []string{"base", "left", "right", "top"}},
		{name: "a file under a package", pkgs: chain, files: []string{"internal/cli/initfiles/x/a.md"},
			want: []string{"internal/cli"}},
		{name: "a .go file under testdata", pkgs: chain, files: []string{"internal/cli/testdata/a.go"},
			want: []string{"internal/cli"}},
		{name: "files of no package", pkgs: append([]pkg{p(".")}, chain...), files: []string{"docs/a.md", "README.md"},
			unmatched_: []string{"README.md", "docs/a.md"}},
		{name: "a root .go file", pkgs: append([]pkg{p(".")}, chain...), files: []string{"embed.go"},
			want: []string{"."}},
		{name: "a removed package", pkgs: []pkg{p("internal/report", "internal/gone"), p("internal")},
			files: []string{"internal/gone/a.go"}, want: []string{"internal/report"}},
		{name: "go.mod", pkgs: chain, files: []string{"go.mod"},
			want: []string{"internal/cli", "internal/report", "internal/state", "other"}},
		{name: "go.sum", pkgs: chain, files: []string{"go.sum"},
			want: []string{"internal/cli", "internal/report", "internal/state", "other"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, unmatched := affected(c.pkgs, c.files)
			if want := full(c.want...); !slices.Equal(got, want) {
				t.Errorf("selected %q, want %q", got, want)
			}
			if !slices.Equal(unmatched, c.unmatched_) {
				t.Errorf("unmatched %q, want %q", unmatched, c.unmatched_)
			}
		})
	}
}

// git runs git in the current directory.
func git(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %q: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// repo makes the current directory an empty repository that reads no config of the caller.
func repo(t *testing.T) {
	t.Helper()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GOFLAGS"} {
		t.Setenv(name, "") // restores it after the test
		os.Unsetenv(name)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	t.Chdir(t.TempDir())
	git(t, "init", "-q", "-b", "main")
	git(t, "config", "user.name", "test")
	git(t, "config", "user.email", "test@example.com")
	git(t, "config", "commit.gpgsign", "false")
}

func commit(t *testing.T) {
	t.Helper()
	git(t, "add", "-A")
	git(t, "commit", "-q", "--allow-empty", "-m", "c")
}

func originMain(t *testing.T) {
	t.Helper()
	git(t, "update-ref", "refs/remotes/origin/main", "HEAD")
}

// module makes a committed module at origin/main: b imports a, c stands alone.
func module(t *testing.T) {
	t.Helper()
	repo(t)
	write(t, "go.mod", "module m\n\ngo 1.22\n")
	write(t, "a/a.go", "package a\n\nconst N = 1\n")
	write(t, "b/b.go", "package b\n\nimport \"m/a\"\n\nconst N = a.N\n")
	write(t, "c/c.go", "package c\n")
	commit(t)
	originMain(t)
}

func runIt(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errs bytes.Buffer
	code := run(args, &out, &errs)
	return out.String(), errs.String(), code
}

func TestChangedFiles(t *testing.T) {
	repo(t)
	for _, name := range []string{"committed", "staged", "unstaged", "old", "same"} {
		write(t, name, name+"\n")
	}
	write(t, ".gitignore", "ignored\n")
	commit(t)
	git(t, "checkout", "-q", "-b", "card")
	git(t, "checkout", "-q", "main")
	write(t, "only-on-main", "x\n")
	commit(t)
	originMain(t)
	git(t, "checkout", "-q", "card")

	write(t, "committed", "2\n")
	git(t, "mv", "old", "new")
	commit(t)
	write(t, "staged", "2\n")
	git(t, "add", "staged")
	write(t, "unstaged", "2\n")
	write(t, "dir/un tracked", "x\n")
	write(t, "ignored", "x\n")
	write(t, "sub/.keep", "")

	t.Chdir("sub") // the paths are the root's wherever it runs
	_, got, err := changedFiles()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	want := []string{"committed", "dir/un tracked", "new", "old", "staged", "sub/.keep", "unstaged"}
	if !slices.Equal(got, want) {
		t.Errorf("changed files %q, want %q", got, want)
	}
}

func TestRunNoOriginMain(t *testing.T) {
	repo(t)
	commit(t)
	_, errs, code := runIt(t)
	if code != 1 || !strings.Contains(errs, "git fetch origin main") {
		t.Errorf("exit %d, stderr %q; want 1 and the fetch command", code, errs)
	}
}

func TestRunNothingChanged(t *testing.T) {
	module(t)
	out, errs, code := runIt(t)
	if want := "changed: no package differs from origin/main\n"; code != 0 || out != want || errs != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want 0 and only %q", code, out, errs, want)
	}
}

func TestRunArguments(t *testing.T) {
	for _, arg := range []string{"-h", "./...", ""} {
		if _, errs, code := runIt(t, arg); code != 2 || !strings.Contains(errs, "usage") {
			t.Errorf("%q: exit %d, stderr %q; want 2 and the usage", arg, code, errs)
		}
	}
}

func TestRunFailingPackage(t *testing.T) {
	module(t)
	write(t, "a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Fatal(\"broken on purpose\") }\n")
	out, errs, code := runIt(t)
	if code == 0 {
		t.Errorf("exit 0, want non-zero")
	}
	for _, want := range []string{"changed: 2 packages", "\nm/a\nm/b\n", "broken on purpose"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout has no %q:\n%s%s", want, out, errs)
		}
	}
}

func TestRunUnformattedFile(t *testing.T) {
	module(t)
	write(t, "c/c.go", "package c\n\nconst  N = 1\n")
	write(t, "a/testdata/x.go", "package  x\n")
	write(t, "b/new.go", "package b\n")
	out, errs, code := runIt(t)
	if want := "gofmt -w on them):\na/testdata/x.go\nc/c.go\n"; code != 1 || !strings.Contains(out, want) {
		t.Errorf("exit %d, want 1 and %q:\n%s%s", code, want, out, errs)
	}
	if !strings.Contains(out, "m/c") || !strings.Contains(out, "[no test files]") {
		t.Errorf("the packages were not tested too:\n%s%s", out, errs)
	}
}

// go list itself must report what the selection relies on: the importer of a package
// that is gone, which then fails to build.
func TestRunRemovedPackage(t *testing.T) {
	module(t)
	if err := os.RemoveAll("a"); err != nil {
		t.Fatal(err)
	}
	out, errs, code := runIt(t)
	if code == 0 || !strings.Contains(out, "changed: 1 packages") || !strings.Contains(out, "\nm/b\n") {
		t.Errorf("exit %d, want non-zero and m/b alone:\n%s%s", code, out, errs)
	}
}

// A package Go's cache cannot judge is tested again each time.
func TestRunUncachedPackage(t *testing.T) {
	module(t)
	write(t, "kit/runner/r.go", "package runner\n")
	write(t, "kit/runner/r_test.go", "package runner\n\nimport \"testing\"\n\nfunc TestR(t *testing.T) {}\n")
	write(t, "c/c_test.go", "package c\n\nimport \"testing\"\n\nfunc TestC(t *testing.T) {}\n")
	runIt(t)
	out, errs, code := runIt(t)
	cached := func(pkg string) bool {
		for _, line := range strings.Split(out, "\n") {
			if fields := strings.Fields(line); len(fields) > 2 && fields[1] == pkg {
				return fields[2] == "(cached)"
			}
		}
		t.Errorf("no go test line for %s:\n%s%s", pkg, out, errs)
		return false
	}
	if c, r := cached("m/c"), cached("m/kit/runner"); code != 0 || !c || r {
		t.Errorf("exit %d, m/c cached %t, m/kit/runner cached %t; want 0, true, false:\n%s", code, c, r, out)
	}
}

func TestUncachedMatchesMakefile(t *testing.T) {
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "UNCACHED_PKGS = "); ok {
			for _, dir := range strings.Fields(value) {
				want = append(want, strings.TrimPrefix(dir, "./"))
			}
		}
	}
	if !slices.Equal(uncached, want) {
		t.Errorf("uncached is %q, the Makefile's UNCACHED_PKGS %q", uncached, want)
	}
}

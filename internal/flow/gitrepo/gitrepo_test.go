package gitrepo_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"berimbau/internal/flow"
	"berimbau/internal/flow/gitrepo"
)

var ctx = context.Background()

// TestMain keeps the machine's git configuration out of every git these tests run,
// gitrepo's included.
func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		os.Setenv(k, v)
	}
	os.Exit(m.Run())
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// project is a clone of a bare remote whose one commit holds .berimbau/board.toml.
// format is the object format, sha1 or sha256.
func project(t *testing.T, format string) (remote, root string) {
	t.Helper()
	needGit(t)
	dir := t.TempDir()
	remote, root = filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	git(t, dir, "init", "--quiet", "--bare", "--object-format="+format, "-b", "main", remote)
	git(t, dir, "clone", "--quiet", remote, root)
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"plan\"\n")
	commit(t, root, "board")
	git(t, root, "push", "--quiet", "-u", "origin", "HEAD:main")
	return remote, root
}

func commit(t *testing.T, dir, msg string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", msg)
}

func local(t *testing.T, r flow.Repo) flow.Local {
	t.Helper()
	l, err := r.Local(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLocalCleanDirtyAndUntracked(t *testing.T) {
	t.Parallel()
	_, root := project(t, "sha1")
	r := gitrepo.New(root)
	clean := flow.Local{Tree: git(t, root, "rev-parse", "HEAD:.berimbau"), Commit: git(t, root, "rev-parse", "HEAD")}
	if got := local(t, r); got != clean || len(got.Tree) != 40 {
		t.Fatalf("clean: %+v, want %+v", got, clean)
	}

	write(t, filepath.Join(root, ".berimbau", "runs", "x", "proc.json"), "{}")
	write(t, filepath.Join(root, ".berimbau", "store", "cards", "x.md"), "x")
	write(t, filepath.Join(root, "src", "main.go"), "package main")
	if got := local(t, r); got != clean {
		t.Fatalf("berimbau's own runs/ and store/ and a file outside .berimbau/ made it %+v", got)
	}

	dirty := clean
	dirty.Problem = flow.Dirty
	write(t, filepath.Join(root, ".berimbau", "agents", "new"), "#!/bin/sh\n")
	if got := local(t, r); got != dirty {
		t.Fatalf("untracked: %+v, want %+v", got, dirty)
	}
	os.Remove(filepath.Join(root, ".berimbau", "agents", "new"))
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"build\"\n")
	if got := local(t, r); got != dirty {
		t.Fatalf("modified: %+v, want %+v", got, dirty)
	}
}

func TestLocalNotGitAndUncommitted(t *testing.T) {
	t.Parallel()
	needGit(t)
	plain := t.TempDir()
	write(t, filepath.Join(plain, ".berimbau", "board.toml"), "")
	if got := local(t, gitrepo.New(plain)); got != (flow.Local{Problem: flow.NotGit}) {
		t.Errorf("not a repository: %+v", got)
	}

	fresh := t.TempDir()
	git(t, fresh, "init", "--quiet")
	write(t, filepath.Join(fresh, ".berimbau", "board.toml"), "")
	if got := local(t, gitrepo.New(fresh)); got != (flow.Local{Problem: flow.Uncommitted}) {
		t.Errorf("no commit yet: %+v", got)
	}
	write(t, filepath.Join(fresh, "README"), "")
	git(t, fresh, "add", "README")
	git(t, fresh, "commit", "--quiet", "-m", "readme")
	want := flow.Local{Commit: git(t, fresh, "rev-parse", "HEAD"), Problem: flow.Uncommitted}
	if got := local(t, gitrepo.New(fresh)); got != want {
		t.Errorf("HEAD without .berimbau/: %+v, want %+v", got, want)
	}
}

// TestProjectBelowTheTopOfTheRepository: .berimbau/ is read from the project, not
// from the top of the work tree.
func TestProjectBelowTheTopOfTheRepository(t *testing.T) {
	t.Parallel()
	needGit(t)
	top := t.TempDir()
	git(t, top, "init", "--quiet")
	write(t, filepath.Join(top, "app", ".berimbau", "board.toml"), "[[step]]\nid = \"plan\"\n")
	commit(t, top, "app")
	got := local(t, gitrepo.New(filepath.Join(top, "app")))
	if want := git(t, top, "rev-parse", "HEAD:app/.berimbau"); got.Tree != want || got.Problem != "" {
		t.Fatalf("Local = %+v, want tree %s", got, want)
	}
}

func TestFetchUpstreamDiffAndFastForward(t *testing.T) {
	t.Parallel()
	remote, root := project(t, "sha1")
	r := gitrepo.New(root)
	before := local(t, r)

	other := filepath.Join(t.TempDir(), "other")
	git(t, root, "clone", "--quiet", remote, other)
	write(t, filepath.Join(other, ".berimbau", "board.toml"), "[[step]]\nid = \"plan\"\n\n[[step]]\nid = \"ship\"\n")
	commit(t, other, "ship")
	git(t, other, "push", "--quiet")
	pushed := flow.Ref{Commit: git(t, other, "rev-parse", "HEAD"), Tree: git(t, other, "rev-parse", "HEAD:.berimbau")}

	if up, err := r.Upstream(ctx); err != nil || up.Commit != before.Commit {
		t.Fatalf("before the fetch: upstream %+v, %v", up, err)
	}
	if err := r.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	up, err := r.Upstream(ctx)
	if err != nil || up != pushed {
		t.Fatalf("after the fetch: upstream %+v, %v; want %+v", up, err, pushed)
	}
	if behind, err := r.IsAncestor(ctx, before.Commit, up.Commit); err != nil || !behind {
		t.Fatalf("IsAncestor(local, upstream) = %v, %v", behind, err)
	}
	diff, err := r.Diff(ctx, before.Tree, up.Tree)
	if err != nil || !strings.Contains(diff, "b/.berimbau/board.toml") || !strings.Contains(diff, `+id = "ship"`) {
		t.Fatalf("Diff = %q, %v", diff, err)
	}
	if all, err := r.Diff(ctx, "", up.Tree); err != nil || !strings.Contains(all, `+id = "plan"`) {
		t.Fatalf("Diff from the empty tree = %q, %v", all, err)
	}
	board, err := r.File(ctx, up.Tree, "board.toml")
	if err != nil || !strings.Contains(string(board), `id = "ship"`) {
		t.Fatalf("File = %q, %v", board, err)
	}

	if err := r.FastForward(ctx); err != nil {
		t.Fatal(err)
	}
	if got := local(t, r); got != (flow.Local{Tree: up.Tree, Commit: up.Commit}) {
		t.Fatalf("after the fast-forward: %+v, want %+v", got, up)
	}
}

func TestAheadAndDiverged(t *testing.T) {
	t.Parallel()
	remote, root := project(t, "sha1")
	r := gitrepo.New(root)
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"mine\"\n")
	commit(t, root, "mine")
	ahead := local(t, r)
	up, err := r.Upstream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if behind, err := r.IsAncestor(ctx, ahead.Commit, up.Commit); err != nil || behind {
		t.Fatalf("ahead: IsAncestor(local, upstream) = %v, %v", behind, err)
	}
	if err := r.FastForward(ctx); !errors.Is(err, flow.ErrDiverged) {
		t.Fatalf("ahead: FastForward = %v, want ErrDiverged", err)
	}

	other := filepath.Join(t.TempDir(), "other")
	git(t, root, "clone", "--quiet", remote, other)
	write(t, filepath.Join(other, ".berimbau", "board.toml"), "[[step]]\nid = \"theirs\"\n")
	commit(t, other, "theirs")
	git(t, other, "push", "--quiet")
	if err := r.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	if up, err = r.Upstream(ctx); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{ahead.Commit, up.Commit}, {up.Commit, ahead.Commit}} {
		if anc, err := r.IsAncestor(ctx, pair[0], pair[1]); err != nil || anc {
			t.Fatalf("diverged: IsAncestor(%s, %s) = %v, %v", pair[0], pair[1], anc, err)
		}
	}
	if err := r.FastForward(ctx); !errors.Is(err, flow.ErrDiverged) {
		t.Fatalf("diverged: FastForward = %v, want ErrDiverged", err)
	}
	if got := local(t, r); got != ahead {
		t.Fatalf("a refused fast-forward moved HEAD: %+v, want %+v", got, ahead)
	}
	if anc, err := r.IsAncestor(ctx, strings.Repeat("e", 40), up.Commit); err != nil || anc {
		t.Fatalf("IsAncestor of an unknown commit = %v, %v", anc, err)
	}
}

func TestNoUpstream(t *testing.T) {
	t.Parallel()
	needGit(t)
	root := t.TempDir()
	git(t, root, "init", "--quiet")
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "[[step]]\nid = \"plan\"\n")
	commit(t, root, "board")
	r := gitrepo.New(root)
	if err := r.Fetch(ctx); err != nil {
		t.Fatalf("Fetch without an upstream: %v", err)
	}
	l := local(t, r)
	if up, err := r.Upstream(ctx); err != nil || up != (flow.Ref{Commit: l.Commit, Tree: l.Tree}) {
		t.Fatalf("Upstream without one = %+v, %v; want HEAD %+v", up, err, l)
	}
	if err := r.FastForward(ctx); err == nil {
		t.Fatal("FastForward without an upstream succeeded")
	}
}

func TestHeadOf(t *testing.T) {
	t.Parallel()
	_, root := project(t, "sha1")
	linked := filepath.Join(t.TempDir(), "linked")
	git(t, root, "worktree", "add", "--quiet", "-b", "side", linked)
	write(t, filepath.Join(linked, "side.txt"), "side")
	commit(t, linked, "side")
	fresh, plain := t.TempDir(), t.TempDir()
	git(t, fresh, "init", "--quiet")
	r := gitrepo.New(root)
	mine, side := git(t, root, "rev-parse", "HEAD"), git(t, linked, "rev-parse", "HEAD")
	if mine == side {
		t.Fatal("the worktree's commit did not move it")
	}
	for _, tc := range []struct{ name, dir, want string }{
		{"a repository", root, mine},
		{"a linked worktree", linked, side},
		{"no commit", fresh, ""},
		{"a plain directory", plain, ""},
	} {
		if got, err := r.HeadOf(ctx, tc.dir); err != nil || got != tc.want {
			t.Errorf("%s: HeadOf = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestSHA256Repository(t *testing.T) {
	t.Parallel()
	remote, root := project(t, "sha256")
	r := gitrepo.New(root)
	l := local(t, r)
	if len(l.Tree) != 64 || len(l.Commit) != 64 || l.Problem != "" || l.Tree != git(t, root, "rev-parse", "HEAD:.berimbau") {
		t.Fatalf("Local = %+v", l)
	}
	other := filepath.Join(t.TempDir(), "other")
	git(t, root, "clone", "--quiet", remote, other)
	write(t, filepath.Join(other, ".berimbau", "board.toml"), "[[step]]\nid = \"ship\"\n")
	commit(t, other, "ship")
	git(t, other, "push", "--quiet")
	if err := r.Fetch(ctx); err != nil {
		t.Fatal(err)
	}
	up, err := r.Upstream(ctx)
	if err != nil || len(up.Tree) != 64 || up.Commit != git(t, other, "rev-parse", "HEAD") {
		t.Fatalf("Upstream = %+v, %v", up, err)
	}
	if diff, err := r.Diff(ctx, "", up.Tree); err != nil || !strings.Contains(diff, `+id = "ship"`) {
		t.Fatalf("Diff from the empty tree = %q, %v", diff, err)
	}
	if err := r.FastForward(ctx); err != nil {
		t.Fatal(err)
	}
	if got := local(t, r); got.Tree != up.Tree {
		t.Fatalf("after the fast-forward: %+v, want tree %s", got, up.Tree)
	}
}

// TestOnlyGitrepoRunsGit: in the engine's code (internal/ and cmd/), every
// exec.Command or exec.CommandContext whose program is "git" is in this package.
// The walk covers only those two trees: kit/ is not the engine, and other
// checkouts nested in the repo (agent worktrees under .claude/) are not this code.
// The tests of internal/archtest are not the engine either: they list files with git.
// Its other files are held to the rule.
func TestOnlyGitrepoRunsGit(t *testing.T) {
	top, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	visit := func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "exec" {
				return true
			}
			prog := 0
			switch sel.Sel.Name {
			case "Command":
			case "CommandContext":
				prog = 1
			default:
				return true
			}
			if len(call.Args) <= prog {
				return true
			}
			lit, ok := call.Args[prog].(*ast.BasicLit)
			if !ok {
				return true
			}
			if s, _ := strconv.Unquote(lit.Value); s == "git" {
				found = append(found, path)
			}
			return true
		})
		return nil
	}
	for _, tree := range []string{"internal", "cmd"} {
		if err := filepath.WalkDir(filepath.Join(top, tree), visit); err != nil {
			t.Fatal(err)
		}
	}
	if len(found) == 0 {
		t.Fatal("found no call that runs git; the scan is broken")
	}
	scans := filepath.Join(top, "internal", "archtest")
	for _, path := range found {
		if filepath.Dir(path) == scans && strings.HasSuffix(path, "_test.go") {
			continue
		}
		if filepath.Dir(path) != here {
			t.Errorf("%s runs git; only internal/flow/gitrepo may", path)
		}
	}
}

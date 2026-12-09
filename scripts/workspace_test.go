package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// workspaceRepo is a checkout whose origin has one commit on main, with berimbau's workspace
// hook and deps at .berimbau/ and card trees under trees.
func workspaceRepo(t *testing.T) (root, trees string, git func(dir string, args ...string) string) {
	t.Helper()
	tmp := t.TempDir()
	origin, root, trees := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "repo"), filepath.Join(tmp, "trees")
	git = func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(tmp, "init", "-q", "--bare", "-b", "main", origin)
	git(tmp, "clone", "-q", origin, root)
	if err := os.MkdirAll(filepath.Join(root, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"workspace", "deps"} {
		hook, err := os.ReadFile(filepath.Join("..", ".berimbau", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".berimbau", name), hook, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/x\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(root, "add", ".")
	git(root, "commit", "-q", "-m", "base")
	git(root, "push", "-q", "origin", "HEAD:main")
	return root, trees, git
}

func prepare(t *testing.T, root, trees, card string) string {
	t.Helper()
	cmd := exec.Command("sh", filepath.Join(root, ".berimbau", "workspace"), "prepare", card)
	cmd.Env = append(os.Environ(), "BERIMBAU_TREES="+trees)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("prepare: %v\n%s", err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// advance pushes a new commit to origin/main from a scratch clone and returns its hash.
func advance(t *testing.T, root string, git func(string, ...string) string) string {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	git(root, "clone", "-q", git(root, "remote", "get-url", "origin"), other)
	if err := os.WriteFile(filepath.Join(other, "later"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(other, "add", ".")
	git(other, "commit", "-q", "-m", "later")
	git(other, "push", "-q", "origin", "HEAD:main")
	return git(other, "rev-parse", "HEAD")
}

// Seen on 2026-12-09: a card's tree prepared early sat on an old main, and its agent built on
// code that no longer matched main.
func TestWorkspaceReuseMovesAnUnstartedTreeToMain(t *testing.T) {
	root, trees, git := workspaceRepo(t)
	dir := prepare(t, root, trees, "01card")
	head := advance(t, root, git)
	prepare(t, root, trees, "01card")
	if got := git(dir, "rev-parse", "HEAD"); got != head {
		t.Errorf("reused tree at %s, want origin/main %s", got, head)
	}
}

func TestWorkspaceReuseLeavesTheCardsOwnWorkAlone(t *testing.T) {
	root, trees, git := workspaceRepo(t)
	dir := prepare(t, root, trees, "01card")
	git(dir, "checkout", "-q", "-b", "card/01card")
	if err := os.WriteFile(filepath.Join(dir, "work"), []byte("work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(dir, "add", ".")
	git(dir, "commit", "-q", "-m", "work")
	mine := git(dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "draft"), []byte("draft\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	advance(t, root, git)
	prepare(t, root, trees, "01card")
	if got := git(dir, "rev-parse", "HEAD"); got != mine {
		t.Errorf("tree with the card's commit moved to %s, want %s", got, mine)
	}
	if _, err := os.Stat(filepath.Join(dir, "draft")); err != nil {
		t.Errorf("uncommitted draft lost: %v", err)
	}
}

// With no BERIMBAU_TREES the trees live under the XDG state dir, named after the checkout,
// and never beside the checkout (they once filled ~/Documents with berimbau-cards).
func TestWorkspaceTreesDefaultToTheStateDir(t *testing.T) {
	root, _, _ := workspaceRepo(t)
	state := t.TempDir()
	cmd := exec.Command("sh", filepath.Join(root, ".berimbau", "workspace"), "prepare", "c1")
	cmd.Env = append(os.Environ(), "BERIMBAU_TREES=", "XDG_STATE_HOME="+state)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if got, want := strings.TrimSpace(string(out)), filepath.Join(state, "berimbau", "trees", "repo", "c1"); got != want {
		t.Fatalf("tree at %s, want %s", got, want)
	}
}

// The hook runs .berimbau/deps in the card's tree: berimbau's downloads the Go modules once
// per go.sum and records it in the tree's git dir, leaving the tree clean.
func TestWorkspaceRunsDepsInTheTree(t *testing.T) {
	root, trees, git := workspaceRepo(t)
	dir := prepare(t, root, trees, "01card")
	stamp := filepath.Join(git(dir, "rev-parse", "--absolute-git-dir"), "go-sum-hash")
	if _, err := os.Stat(stamp); err != nil {
		t.Fatalf("deps did not run in the tree: %v", err)
	}
	if out := git(dir, "status", "--porcelain"); out != "" {
		t.Errorf("deps left the tree dirty:\n%s", out)
	}
}

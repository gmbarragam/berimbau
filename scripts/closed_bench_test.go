package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestClosedBench times `berimbau status` on boards of 50, 200 and 800 closed cards with
// the binary of origin/main and of this checkout, on one store (scripts/closed-bench):
//
//	go test -count=1 -v ./scripts -run TestClosedBench -args -verify
func TestClosedBench(t *testing.T) {
	needScenarios(t)
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	base, bin := t.TempDir(), t.TempDir()
	tree := filepath.Join(base, "tree")
	run(repo, "git", "worktree", "add", "--detach", tree, "origin/main")
	t.Cleanup(func() { exec.Command("git", "-C", repo, "worktree", "remove", "--force", tree).Run() })
	run(tree, "go", "build", "-o", filepath.Join(bin, "main"), "./cmd/berimbau")
	run(repo, "go", "build", "-o", filepath.Join(bin, "new"), "./cmd/berimbau")
	script := filepath.Join(repo, "scripts", "closed-bench")
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	t.Logf("\n%s", run(repo, "python3", script, filepath.Join(bin, "main"), filepath.Join(bin, "new")))
}

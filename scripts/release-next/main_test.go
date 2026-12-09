package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "berimbau/internal/testenv"
)

// repo is a git repository with VERSION 0.1.0 and the given commit subjects, in order;
// a subject "tag vX.Y.Z" tags the commit before it.
func repo(t *testing.T, subjects ...string) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "VERSION"), []byte("0.1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "chore: start")
	for _, s := range subjects {
		if tag, ok := strings.CutPrefix(s, "tag "); ok {
			git("tag", tag)
			continue
		}
		git("commit", "-q", "--allow-empty", "-m", s)
	}
	return dir
}

func TestNextVersion(t *testing.T) {
	for _, c := range []struct {
		name     string
		subjects []string
		want     string
	}{
		{"first release is VERSION", []string{"feat: a"}, "0.1.0"},
		{"feat raises the minor", []string{"tag v0.1.0", "fix: a", "feat(cli): b"}, "0.2.0"},
		{"fix only raises the patch", []string{"tag v0.1.0", "fix(engine): a", "fix!: b"}, "0.1.1"},
		{"docs and tests make no release", []string{"tag v0.1.0", "docs: a", "test(x): b", "chore: c"}, ""},
		{"only commits after the last tag count", []string{"feat: old", "tag v0.3.2", "fix: new"}, "0.3.3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _, err := nextVersion(repo(t, c.subjects...))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("next = %q, want %q", got, c.want)
			}
		})
	}
}

func TestWritePutsTheNextVersionInVERSION(t *testing.T) {
	dir := repo(t, "tag v0.1.0", "feat: a")
	if code := run([]string{"--write"}, dir); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "VERSION")); string(got) != "0.2.0\n" {
		t.Errorf("VERSION = %q, want 0.2.0", got)
	}
	if code := run([]string{"--write"}, repo(t, "tag v0.1.0", "docs: a")); code != 1 {
		t.Errorf("no release due: exit %d, want 1", code)
	}
}

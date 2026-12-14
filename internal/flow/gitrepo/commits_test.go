package gitrepo_test

import (
	"path/filepath"
	"testing"

	"berimbau/internal/flow/gitrepo"
)

func TestCommitsCountsOnlyFlowChanges(t *testing.T) {
	t.Parallel()
	_, root := project(t, "sha1")
	r := gitrepo.New(root)
	from := git(t, root, "rev-parse", "HEAD")
	for _, f := range []string{"README.md", ".berimbau/board.toml", ".berimbau/checks/tests"} {
		write(t, filepath.Join(root, f), "changed "+f+"\n")
		commit(t, root, f)
	}
	to := git(t, root, "rev-parse", "HEAD")
	if n, err := r.Commits(ctx, from, to); err != nil || n != 2 {
		t.Fatalf("Commits = %d, %v, want 2", n, err)
	}
	if n, err := r.Commits(ctx, to, to); err != nil || n != 0 {
		t.Fatalf("an empty range: %d, %v, want 0", n, err)
	}
	if name, err := r.UpstreamName(ctx); err != nil || name != "origin/main" {
		t.Fatalf("UpstreamName = %q, %v", name, err)
	}
}

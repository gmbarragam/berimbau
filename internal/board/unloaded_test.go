package board_test

import (
	"testing"

	"berimbau/internal/board"
)

// TestUnloadedHasNoStepsOrRepos: the placeholder for a board that did not load answers
// every read without a panic.
func TestUnloadedHasNoStepsOrRepos(t *testing.T) {
	b := board.Unloaded("/project")
	if b.Root != "/project" {
		t.Errorf("Root = %q", b.Root)
	}
	if _, _, ok := b.Repo(""); !ok {
		t.Error(`Repo("") is not ok`)
	}
	if _, ok := b.Step("x"); ok {
		t.Error(`Step("x") is ok`)
	}
	b.Limits("x")
	if b.Workspace != "" || len(b.Steps) != 0 || len(b.Repos.ByName) != 0 {
		t.Errorf("not empty: %+v", b)
	}
}

package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMoveOnEmptyCardDirIsNoCard: a card directory that holds no page (a create that died
// after its mkdir) is no card: move fails with no card and writes no page.
func TestMoveOnEmptyCardDirIsNoCard(t *testing.T) {
	r := activeBoard(t)
	id := newID(t, r, "real")
	found, _ := filepath.Glob(filepath.Join(r.root, ".berimbau", "store", "*", "*", "cards", id, "events"))
	if len(found) == 0 {
		found, _ = filepath.Glob(filepath.Join(r.root, ".berimbau", "store", "*", "cards", id, "events"))
	}
	if len(found) != 1 {
		t.Fatalf("card dir of %s: %v", id, found)
	}
	cards := filepath.Dir(filepath.Dir(found[0]))
	empty := filepath.Join(cards, "01zzzzzzzzzzzzzzzzzzzzzzzz", "events")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := r.run("move", "01zz", "build")
	if code == 0 || !strings.Contains(errOut, `no card "01zz"`) {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
		t.Errorf("pages written under the empty directory: %v %v", entries, err)
	}
}

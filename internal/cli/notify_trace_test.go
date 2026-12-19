package cli_test

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNotifierPassMakesNoFullList: with a notifier on, a command whose own work lists
// only part of the store stays that way: its notifier pass does too.
func TestNotifierPassMakesNoFullList(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	path := filepath.Join(p.root, "ana.toml")
	write(t, path, "identity = \"github:ana\"\nmachine = \"laptop\"\n[[notifier]]\nname = \"n\"\nargv = [\"true\"]\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", path)
	p.ok(&struct{}{}, "update", "--yes")
	var c card
	p.ok(&c, "add", "a card")
	if _, err := os.Stat(filepath.Join(p.root, ".berimbau", "runs", "notify", "cursor.json")); err != nil {
		t.Fatalf("no cursor after the first command: %v", err)
	}

	dir := traceFresh(t)
	if _, errOut, code := p.run("steer", c.ID, "hello"); code != 0 {
		t.Fatalf("steer: %d %s", code, errOut)
	}
	spans, _ := traceOf(t, dir)
	for _, name := range []string{"store.above.list", "store.below.list"} {
		if n := countSpans(spans, name); n != 0 {
			t.Errorf("%d %s spans, want none", n, name)
		}
	}
	if countSpans(spans, "store.below.list_under") == 0 || countSpans(spans, "store.below.names") == 0 {
		t.Errorf("the trace recorded no scoped read: %+v", spans)
	}
}

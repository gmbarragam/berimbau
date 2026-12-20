package cli_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestAnotherKindOfStoreIsRefused: with kind edited alone every card would seem gone, so
// each command says where the board is instead, in both directions.
func TestAnotherKindOfStoreIsRefused(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{
		{"file", "sqlite", `kind is "sqlite", and the board in %s is in files`},
		{"sqlite", "file", `kind is "file", and the board in %s is in SQLite`},
	} {
		t.Run(tc.from+" to "+tc.to, func(t *testing.T) {
			p, _, registry := copyWorld(t)
			config := filepath.Join(filepath.Dir(registry), "config.toml")
			root := t.TempDir()
			set := func(kind string) {
				write(t, config, fmt.Sprintf("identity = \"github:ana\"\nmachine = \"laptop\"\n[store]\nkind = %q\nroot = %q\n", kind, root), 0o644)
			}
			set(tc.from)
			p.ok(&struct{}{}, "update", "--yes")
			p.ok(&struct{}{}, "add", "--no-take", "first card")
			set(tc.to)
			for _, args := range [][]string{{"status"}, {"add", "--no-take", "second card"}} {
				_, stderr, code := p.run(args...)
				if want := fmt.Sprintf(tc.want, root); code == 0 || !strings.Contains(stderr, want) || !strings.Contains(stderr, "copy-store") {
					t.Errorf("%v: exit %d, %q; want %q", args, code, stderr, want)
				}
			}

			moved := filepath.Join(t.TempDir(), "moved.toml")
			write(t, moved, fmt.Sprintf("identity = \"github:ana\"\nmachine = \"laptop\"\n[store]\nkind = %q\nroot = %q\n", tc.to, root), 0o644)
			set(tc.from)
			p.ok(&struct{}{}, "copy-store", moved)
			set(tc.to)
			if stdout, stderr, code := p.run("status"); code != 0 || !strings.Contains(stdout, "first card") || strings.Contains(stdout, "second card") {
				t.Errorf("after copy-store: exit %d\n%s%s", code, stdout, stderr)
			}
		})
	}
}

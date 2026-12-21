package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"berimbau/internal/config"
)

// TestUpdateCheckKey: absent is true, and the check's own reading needs no identity.
func TestUpdateCheckKey(t *testing.T) {
	for _, c := range []struct {
		line string
		want bool
		bad  bool
	}{
		{"", true, false},
		{"update_check = true", true, false},
		{"update_check = false", false, false},
		{`update_check = "false"`, false, true},
		{"update_check =", false, true},
	} {
		got, err := load(t, "identity = \"github:ana\"\n"+c.line+"\n")
		switch {
		case c.bad && err == nil:
			t.Errorf("%q: Load accepted it", c.line)
		case !c.bad && err != nil:
			t.Errorf("%q: %v", c.line, err)
		case !c.bad && got.UpdateCheck != c.want:
			t.Errorf("%q: UpdateCheck %v, want %v", c.line, got.UpdateCheck, c.want)
		}

		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(c.line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		on, err := config.UpdateCheck(path)
		if on != c.want || (err != nil) != c.bad {
			t.Errorf("%q: UpdateCheck = %v, %v, want %v (error %v)", c.line, on, err, c.want, c.bad)
		}
	}
	if on, err := config.UpdateCheck(filepath.Join(t.TempDir(), "none.toml")); !on || err != nil {
		t.Errorf("a missing file: %v, %v, want on", on, err)
	}
}

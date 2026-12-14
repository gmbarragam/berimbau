package systemd_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/systemd"
)

func TestLinger(t *testing.T) {
	// loginctl puts a fake alone on PATH and returns the log of its arguments.
	loginctl := func(t *testing.T, script string) (log string) {
		t.Helper()
		dir := t.TempDir()
		log = filepath.Join(dir, "calls.log")
		body := "#!/bin/sh\necho \"$*\" >>'" + log + "'\n" + script
		if err := os.WriteFile(filepath.Join(dir, "loginctl"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", dir)
		return log
	}
	for _, c := range []struct {
		name, script string
		on           bool
		err          string
	}{
		{"yes", "echo yes\n", true, ""},
		{"no", "echo no\n", false, ""},
		{"loginctl fails", "echo 'no bus' >&2\nexit 1\n", false, "no bus"},
		{"neither", "echo\n", false, "not yes or no"},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := loginctl(t, c.script)
			on, err := systemd.Linger(context.Background(), "ana")
			if on != c.on || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("Linger = %v, %v", on, err)
			}
			if got, _ := os.ReadFile(log); string(got) != "show-user ana --property=Linger --value\n" {
				t.Errorf("loginctl was called with %q", got)
			}
		})
	}
	t.Run("loginctl is missing", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		if on, err := systemd.Linger(context.Background(), "ana"); on || err == nil || !strings.Contains(err.Error(), "not on PATH") {
			t.Errorf("Linger = %v, %v", on, err)
		}
	})
}

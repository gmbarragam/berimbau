package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/config"
)

func load(t *testing.T, toml string) (*config.Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	return config.Load(path, "/work/proj")
}

func TestMachineFromHostname(t *testing.T) {
	for host, want := range map[string]string{
		"PC":                    "pc",
		"My Laptop.local":       "my-laptop.local",
		"DESKTOP-ÁB12":          "desktop--b12",
		strings.Repeat("h", 70): strings.Repeat("h", 64),
	} {
		if got := config.MachineFromHostname(host); got != want {
			t.Errorf("MachineFromHostname(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	c, err := load(t, `
identity = "github:ana"
machine = "laptop"
consent = "step"
kill_grace = "3s"
[store]
root = "data/events"
[env]
"agent:fixer" = ["GOFLAGS"]
`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Identity != "github:ana" || c.Machine != "laptop" || c.Consent != "step" || c.KillGrace != 3*time.Second || c.InlineWait != 20*time.Second {
		t.Fatalf("config = %+v", c)
	}
	if c.Store.Kind != "file" || c.Store.Root != "/work/proj/data/events" {
		t.Fatalf("store = %+v, want file at the project-relative root", c.Store)
	}
}

func TestLoadDefaultsMachineToHostname(t *testing.T) {
	c, err := load(t, `identity = "github:ana"`)
	host, _ := os.Hostname()
	if want := config.MachineFromHostname(host); err != nil || c.Machine != want {
		t.Fatalf("Load = %+v, %v; want machine %q", c, err, want)
	}
	if c.Store.Root != "/work/proj/.berimbau/store" || c.Consent != "card" {
		t.Fatalf("store root = %q, consent %q; want the defaults", c.Store.Root, c.Consent)
	}
}

func TestLoadRejects(t *testing.T) {
	for _, tc := range []struct{ name, toml, want string }{
		{"uppercase machine", "identity = \"github:ana\"\nmachine = \"PC\"\n", `machine: name "PC" must match`},
		{"sanitized machine", "identity = \"github:ana\"\nmachine = \"task-breakdown-and-plan\"\n", "sanitizer"},
		{"no identity", "machine = \"laptop\"\n", "identity is not set"},
		{"ai-memory store", "identity = \"github:ana\"\nmachine = \"pc\"\n[store]\nkind = \"ai-memory\"\n", "not built yet"},
		{"bad duration", "identity = \"github:ana\"\nmachine = \"pc\"\nkill_grace = \"soon\"\n", "kill_grace"},
		{"unknown key", "identity = \"github:ana\"\nmachine = \"pc\"\nconsent_scope = \"card\"\n", `unknown key "consent_scope"`},
		{"bad consent", "identity = \"github:ana\"\nmachine = \"pc\"\nconsent = \"run\"\n", `consent "run" must be card or step`},
		{"bad env key", "identity = \"github:ana\"\nmachine = \"pc\"\n[env]\nfixer = [\"X\"]\n", `env key "fixer"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(t, tc.toml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

func TestLoadMissingFileNeedsIdentity(t *testing.T) {
	_, err := config.Load(filepath.Join(t.TempDir(), "absent.toml"), "/p")
	if err == nil || !strings.Contains(err.Error(), "identity is not set") {
		t.Fatalf("Load = %v", err)
	}
}

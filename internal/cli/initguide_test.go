package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/cli"
)

// A trial card's events must not reach a store that others share.
func TestGuidedInitSharedStore(t *testing.T) {
	for name, c := range map[string]struct {
		config string
		skips  bool
	}{
		"no store table": {"identity = \"github:ana\"\n", false},
		"a file store":   {"[store]\nkind = \"file\"\n", false},
		"a store root":   {"[store]\nroot = \"/x\"\n", false},
		"ai-memory":      {"[store]\nkind = \"ai-memory\"\nurl = \"http://127.0.0.1:1\"\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			write(t, path, c.config, 0o644)
			why := cli.TrialSkip(path)
			if c.skips != strings.Contains(why, `kind "ai-memory"`) || !c.skips && why != "" {
				t.Errorf("trialSkip = %q, skips %v", why, c.skips)
			}
		})
	}
	if why := cli.TrialSkip(filepath.Join(t.TempDir(), "none.toml")); why != "" {
		t.Errorf("no config: %q", why)
	}
}

func TestGuidedInitOnDarwinNamesServe(t *testing.T) {
	log, unit := fakeSystemctl(t)
	defer cli.SetGOOS("darwin")()
	var out strings.Builder
	// No input at all: a question would end in an error.
	if err := cli.GuideService(strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "run `berimbau serve` in a terminal") {
		t.Errorf("output: %q", out.String())
	}
	if data, err := os.ReadFile(log); !os.IsNotExist(err) {
		t.Errorf("systemctl was called: %q %v", data, err)
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Errorf("the unit: %v", err)
	}
}

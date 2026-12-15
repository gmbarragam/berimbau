package board_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/board"
)

func TestStepWeightResolves(t *testing.T) {
	b, err := board.Load(project(t, "[defaults]\nweight = 2\n[[step]]\nid = \"own\"\nweight = 3\n[[step]]\nid = \"inherits\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	bare, err := board.Load(project(t, "[[step]]\nid = \"only\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		step      string
		got, want int
	}{
		{"step over defaults", b.Limits("own").Units(), 3},
		{"defaults", b.Limits("inherits").Units(), 2},
		{"unset", bare.Limits("only").Units(), 1},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: units %d, want %d", tc.step, tc.got, tc.want)
		}
	}
}

func TestWeightZeroResolves(t *testing.T) {
	const hooked = "workspace = \".berimbau/ws\"\n"
	load := func(toml string) *board.Board {
		t.Helper()
		root := project(t, hooked+toml)
		if err := os.WriteFile(filepath.Join(root, ".berimbau", "ws"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		b, err := board.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		name, toml string
		want       int
	}{
		{"step 0", "[[step]]\nid = \"a\"\nweight = 0\n", 0},
		{"unset", "[[step]]\nid = \"a\"\n", 1},
		{"defaults 0", "[defaults]\nweight = 0\n[[step]]\nid = \"a\"\n", 0},
		{"step over defaults 0", "[defaults]\nweight = 0\n[[step]]\nid = \"a\"\nweight = 2\n", 2},
		{"step 0 over defaults", "[defaults]\nweight = 2\n[[step]]\nid = \"a\"\nweight = 0\n", 0},
	} {
		if got := load(tc.toml).Limits("a").Units(); got != tc.want {
			t.Errorf("%s: units %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestNegativeWeightIsRefused(t *testing.T) {
	for where, toml := range map[string]string{
		"[defaults]": "[defaults]\nweight = -1\n[[step]]\nid = \"a\"\n",
		`step "a"`:   "[[step]]\nid = \"a\"\nweight = -1\n",
	} {
		_, err := board.Load(project(t, toml))
		if err == nil || !strings.Contains(err.Error(), where+": weight must not be negative") {
			t.Errorf("weight = -1 in %s: Load error %v", where, err)
		}
	}
}

// TestWeightZeroNeedsWorkspace: with the hook the same boards load, as
// TestWeightZeroResolves shows.
func TestWeightZeroNeedsWorkspace(t *testing.T) {
	for _, toml := range []string{
		"[[step]]\nid = \"x\"\nweight = 0\n",
		"[defaults]\nweight = 0\n[[step]]\nid = \"x\"\n",
	} {
		_, err := board.Load(project(t, toml))
		if err == nil || !strings.Contains(err.Error(), `step "x": weight = 0 needs the workspace hook`) {
			t.Errorf("%q: Load error %v", toml, err)
		}
	}
}

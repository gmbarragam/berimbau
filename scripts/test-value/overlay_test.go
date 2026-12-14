package main

import (
	"slices"
	"testing"
)

func TestOverlayReachesBuiltBinary(t *testing.T) {
	skipShort(t)
	code, out, errOut := runTool(t, "./testdata/built")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, r := range rows(out) {
		if r[2] == "zero-return" && r[3] == "killed" && r[4] == "TestBuiltBinary" {
			return
		}
	}
	t.Fatalf("no mutant of the command is killed by the test that runs it:\n%s", out)
}

func TestOverlayKeepsGOFLAGS(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ overlay, want string }{
		"plain":  {"/tmp/o.json", "GOFLAGS=-tags=x -overlay=/tmp/o.json"},
		"spaced": {"/tmp/a b/o.json", "GOFLAGS=-tags=x '-overlay=/tmp/a b/o.json'"},
		"quote":  {"/tmp/a 'b/o.json", `GOFLAGS=-tags=x "-overlay=/tmp/a 'b/o.json"`},
	} {
		got, err := withOverlay([]string{"A=1", "GOFLAGS=-tags=x"}, c.overlay)
		if want := []string{"A=1", c.want}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v, want %q", name, got, err, want)
		}
	}
}

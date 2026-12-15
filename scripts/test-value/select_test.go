package main

import (
	"slices"
	"strings"
	"testing"
)

func TestRunAndSkipSelectTests(t *testing.T) {
	skipShort(t)
	for flag, want := range map[string]string{"--run": "TestAbsNegative\t", "--skip": "TestUseless\t"} {
		code, out, errOut := runTool(t, flag, "^TestAbsNegative$", tinyPkg)
		if code != 0 {
			t.Fatalf("%s: exit %d: %s", flag, code, errOut)
		}
		if got := section(out, "per test"); len(got) != 1 || !strings.HasPrefix(got[0], want) {
			t.Errorf("%s: per test %q, want only %q", flag, got, want)
		}
	}
}

func TestRunMatchingNoTestSaysSo(t *testing.T) {
	skipShort(t)
	code, _, errOut := runTool(t, "--run", "^TestNoSuch$", tinyPkg)
	if code != 1 || !strings.Contains(errOut, "no test ran") {
		t.Errorf("exit %d, stderr %q, want exit 1 saying no test ran", code, errOut)
	}
}

func TestIDsSelectsMutants(t *testing.T) {
	skipShort(t)
	code, out, errOut := runTool(t, "--ids", "2,1,2", tinyPkg)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var ids []string
	for _, r := range rows(out) {
		ids = append(ids, r[0])
	}
	if !slices.Equal(ids, []string{"1", "2"}) {
		t.Errorf("ran mutants %q, want 1 and 2 once each", ids)
	}
}

func TestIDsRejectsUnknown(t *testing.T) {
	t.Parallel()
	for _, ids := range []string{"999999", "", "a", "0", "1,"} {
		if code, _, errOut := runTool(t, "--ids", ids, tinyPkg); code != 2 || !strings.Contains(errOut, "--ids") {
			t.Errorf("--ids %q: exit %d, stderr %q, want exit 2", ids, code, errOut)
		}
	}
}

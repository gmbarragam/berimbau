package cli

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// redirected runs redirect on the words of args and joins what comes out.
func redirected(t *testing.T, table []deprecation, args string) (out, notice string) {
	t.Helper()
	words, notice, err := redirect(table, strings.Fields(args))
	if err != nil {
		t.Fatalf("redirect %q: %v", args, err)
	}
	return strings.Join(words, " "), notice
}

func TestDeprecatedCommandRunsReplacement(t *testing.T) {
	out, notice := redirected(t, []deprecation{{"old", "status", "0.3.0", ""}}, "old --json")
	if out != "status --json" || notice != `"old" is deprecated since 0.3.0: use "berimbau status"` {
		t.Errorf("got %q, notice %q", out, notice)
	}
	if out, _ := redirected(t, []deprecation{{"boards halt", "boards pause", "0.3.0", ""}}, "boards halt x"); out != "boards pause x" {
		t.Errorf("subcommand: got %q", out)
	}

	// Through Main: the replacement runs, and only stderr carries the notice.
	saved := deprecations
	t.Cleanup(func() { deprecations = saved })
	deprecations = []deprecation{{"old", "version", "0.3.0", ""}}
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"old", "--json"}, strings.NewReader(""), &stdout, &stderr, nil); code != exitOK {
		t.Fatalf("exit %d: %s", code, &stderr)
	}
	if !json.Valid(stdout.Bytes()) || !strings.Contains(stdout.String(), `"version"`) {
		t.Errorf("stdout = %q, want version's JSON alone", &stdout)
	}
	if want := "berimbau: \"old\" is deprecated since 0.3.0: use \"berimbau version\"\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", &stderr, want)
	}
}

func TestDeprecatedFlagRunsReplacement(t *testing.T) {
	table := []deprecation{
		{"status --own", "status --mine", "0.3.0", ""},
		{"back --into", "back --to", "0.3.0", ""},
	}
	for args, want := range map[string]string{
		"status --own":          "status --mine",
		"status -own --json":    "status --mine --json",
		"back c r --into=build": "back c r --to=build",
		"back c --into build r": "back c --to build r",
	} {
		if out, notice := redirected(t, table, args); out != want || !strings.Contains(notice, "is deprecated since 0.3.0") {
			t.Errorf("%q: got %q, notice %q; want %q", args, out, notice, want)
		}
	}
	for _, args := range []string{"inbox --own", "status -- --own", "add -- --into=x"} {
		if out, notice := redirected(t, table, args); out != args || notice != "" {
			t.Errorf("%q: got %q, notice %q; want it untouched", args, out, notice)
		}
	}
}

func TestRemovedNameNamesReplacement(t *testing.T) {
	for args, table := range map[string][]deprecation{
		"old --json":   {{"old", "status", "0.3.0", "0.4.0"}},
		"status --own": {{"status --own", "status --mine", "0.3.0", "0.4.0"}},
	} {
		_, _, err := redirect(table, strings.Fields(args))
		if err == nil || !strings.Contains(err.Error(), `"berimbau `+table[0].replacement+`"`) {
			t.Errorf("%q: err = %v, want one naming %q", args, err, table[0].replacement)
		}
	}
}

func TestRedirectLeavesOthers(t *testing.T) {
	table := []deprecation{{"old", "status", "0.3.0", ""}}
	for _, c := range []struct {
		table []deprecation
		args  []string
	}{{table, nil}, {table, []string{"nosuch", "old"}}, {nil, []string{"old", "--json"}}} {
		out, notice, err := redirect(c.table, c.args)
		if err != nil || notice != "" || !slices.Equal(out, c.args) {
			t.Errorf("redirect(%v) = %q, %q, %v", c.args, out, notice, err)
		}
	}
}

func TestDeprecationRowsAreComplete(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range deprecations {
		if d.name == "" || d.replacement == "" || d.deprecatedIn == "" {
			t.Errorf("row %+v: name, replacement and deprecatedIn are required", d)
		}
		if seen[d.name] {
			t.Errorf("%q has two rows", d.name)
		}
		seen[d.name] = true
		if !takes(strings.Fields(d.replacement), nil) {
			t.Errorf("row %q: the replacement %q does not exist", d.name, d.replacement)
		}
	}
}

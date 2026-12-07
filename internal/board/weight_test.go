package board_test

import (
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

func TestWeightBelowOneIsRefused(t *testing.T) {
	for _, w := range []string{"0", "-1"} {
		for where, toml := range map[string]string{
			"[defaults]": "[defaults]\nweight = " + w + "\n[[step]]\nid = \"a\"\n",
			`step "a"`:   "[[step]]\nid = \"a\"\nweight = " + w + "\n",
		} {
			_, err := board.Load(project(t, toml))
			if err == nil || !strings.Contains(err.Error(), where+": weight must be at least 1") {
				t.Errorf("weight = %s in %s: Load error %v", w, where, err)
			}
		}
	}
}

package engine

import (
	"slices"
	"testing"
)

func TestShortIDs(t *testing.T) {
	for _, c := range []struct {
		name      string
		ids, want []string
	}{
		{"none", []string{}, []string{}},
		{"one", []string{"abcdefghijklmnop"}, []string{"abcdefgh"}},
		{"12 shared", []string{"abcdefghijklAzzz", "abcdefghijklBzzz"}, []string{"abcdefghijklA", "abcdefghijklB"}},
		{"last rune", []string{"abcdefghij1", "abcdefghij2"}, []string{"abcdefghij1", "abcdefghij2"}},
		{"short id", []string{"abc", "b"}, []string{"abc", "b"}},
		// The middle id needs what the longer of its two neighbours asks.
		{"neighbours", []string{"aaaaaaaaaa1z", "aaaaaaaaaa2y", "aaaaaaaab000"},
			[]string{"aaaaaaaaaa1", "aaaaaaaaaa2", "aaaaaaaab"}},
	} {
		if got := shortIDs(c.ids); !slices.Equal(got, c.want) {
			t.Errorf("%s: shortIDs(%q) = %q, want %q", c.name, c.ids, got, c.want)
		}
	}
}

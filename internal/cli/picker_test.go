package cli_test

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"berimbau/internal/cli"
)

const up, down = "\x1b[A", "\x1b[B"

// platformPicker has the cursor on its default, the first option.
func platformPicker(why string) cli.Picker {
	return cli.NewPicker("Platform local|github", why, 0, []string{"local", "github"}, []string{"no pull requests", "through gh"})
}

func TestPickerView(t *testing.T) {
	want := []string{
		"Platform local|github",
		"> local   no pull requests (default)",
		"  github  through gh",
		"platform: local is the choice here: no origin",
	}
	if got := platformPicker("platform: local is the choice here: no origin").View(80); !slices.Equal(got, want) {
		t.Errorf("view:\n%q\nwant:\n%q", got, want)
	}
	if got := platformPicker("").View(80); !slices.Equal(got, want[:3]) {
		t.Errorf("view with no why:\n%q\nwant:\n%q", got, want[:3])
	}
	got := cli.NewPicker("Commit these?", "", 1, []string{"yes", "no"}, nil).View(80)
	if want := []string{"Commit these?", "  yes", "> no (default)"}; !slices.Equal(got, want) {
		t.Errorf("confirm:\n%q\nwant:\n%q", got, want)
	}
}

// at is the value the cursor is on: the one Enter would pick.
func at(p cli.Picker) string {
	_, said := p.Press("\r")
	return strings.TrimPrefix(said, "done: ")
}

func TestPickerMoves(t *testing.T) {
	for _, c := range []struct{ keys, want string }{
		{down, "github"},
		{down + up, "local"},
		{"j", "github"},
		{"jk", "local"},
		{up, "local"},
		{down + down, "github"},
		{down + down + up, "local"},
	} {
		p, said := platformPicker("").Press(c.keys)
		if said != "" || at(p) != c.want {
			t.Errorf("after %q: at %q (%q), want %q", c.keys, at(p), said, c.want)
		}
	}
}

func TestPickerEnter(t *testing.T) {
	second := cli.NewPicker("Runner claude|none", "", 1, []string{"claude", "none"}, nil)
	for _, c := range []struct {
		picker     cli.Picker
		keys, want string
	}{
		{platformPicker(""), "\r", "done: local"},
		{second, "\r", "done: none"},
		{platformPicker(""), down + "\r", "done: github"},
		{platformPicker(""), down + "\n", "done: github"},
	} {
		if _, said := c.picker.Press(c.keys); said != c.want {
			t.Errorf("after %q: %q, want %q", c.keys, said, c.want)
		}
	}
}

func TestPickerCancel(t *testing.T) {
	for name, keys := range map[string]string{"esc": "\x1b", "ctrl-c": "\x03", "ctrl-d": "\x04"} {
		if _, said := platformPicker("").Press(keys); said != "cancelled" {
			t.Errorf("%s: %q", name, said)
		}
	}
}

func TestPickerLetters(t *testing.T) {
	yes := cli.NewPicker("Commit these?", "", 0, []string{"yes", "no"}, nil)
	for _, c := range []struct{ keys, want string }{
		{"n", "no"},
		{"N", "no"},
		{"ny", "yes"},
		{"nY", "yes"},
		{"x", "yes"},
		{"\x7f", "yes"},
		{"\x1b[C", "yes"}, // right arrow: keyIgnore
		{"nx\x7f\x1b[C", "no"},
	} {
		p, said := yes.Press(c.keys)
		if said != "" || at(p) != c.want {
			t.Errorf("after %q: at %q (%q), want %q and no pick", c.keys, at(p), said, c.want)
		}
	}
}

func TestPickerViewWidth(t *testing.T) {
	why := "platform: local is the choice here: gh repo view failed:\nHTTP 401: Bad credentials (https://api.github.com/graphql)"
	p := cli.NewPicker("Merge the pull requests of two-way doors by itself?", why, 0,
		[]string{"local", "github"}, []string{strings.Repeat("a long hint ", 4), strings.Repeat("another ", 6)})
	lines := p.View(30)
	for _, l := range lines {
		if utf8.RuneCountInString(l) > 30 || strings.Contains(l, "\n") {
			t.Errorf("line %q", l)
		}
	}
	// A word longer than the width is split, so compare with no spaces at all.
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
	if got := squeeze(strings.Join(lines[3:], " ")); got != squeeze(why) {
		t.Errorf("why:\n%q", lines[3:])
	}
}

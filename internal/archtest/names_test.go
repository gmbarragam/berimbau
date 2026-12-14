package archtest_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// oldName is a removed command as someone would type it. The names are spelled here, not
// taken from the command line's own map, so the pattern does not match itself.
var oldName = regexp.MustCompile(`\bberimbau\s+(` + strings.Join([]string{"new", "approve", "reject"}, "|") + `)\b`)

// oldNameLines are the lines of text on which a removed command starts.
func oldNameLines(text string) (lines []int) {
	for _, m := range oldName.FindAllStringIndex(text, -1) {
		lines = append(lines, 1+strings.Count(text[:m[0]], "\n"))
	}
	return lines
}

func TestTrackedTextUsesCurrentNames(t *testing.T) {
	read := 0
	for _, name := range files(t, repo) {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted here, still listed
		}
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(data, 0) {
			continue
		}
		read++
		for _, line := range oldNameLines(string(data)) {
			t.Errorf("%s:%d names a removed command", name, line)
		}
	}
	if read == 0 {
		t.Error("read no file: the scan is broken")
	}
}

func TestOldNameScanReports(t *testing.T) {
	const tool = "berimbau"
	for _, c := range []struct {
		in   string
		want []int
	}{
		{"", nil},
		{"a\nb\n" + tool + " new x\n", []int{3}},
		{"run " + tool + "\n  approve 01", []int{1}},
		{tool + " reject a\n" + tool + " new b", []int{1, 2}},
		{tool + " newer", nil},
		{tool + " add", nil},
		{"new", nil},
	} {
		if got := oldNameLines(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%q: lines %v, want %v", c.in, got, c.want)
		}
	}
}

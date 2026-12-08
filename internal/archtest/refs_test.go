// Package archtest_test holds tests about the repository as a whole: that section
// references name a heading, and that the import rules of docs/v1-engine-core.md
// hold.
package archtest_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// sign is the section sign. This file is scanned too, so it never holds the
// character: the cases below write it as {S}.
const sign = string(rune(0xa7))

var (
	headingLine   = regexp.MustCompile(`^#{2,6}[ \t]+(\d+(?:\.\d+)*)\.?(?:[ \t]|$)`)
	fenceLine     = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})(.*)$")
	sectionNumber = regexp.MustCompile(`^\d+(?:\.\d+)*`)
	designBefore  = regexp.MustCompile(`(?:^|[^\w/.-])(?:design|docs/v1-engine-core\.md)$`)
	briefBefore   = regexp.MustCompile(`(?:^|[^\w/.-])(?:brief|docs/v1-brief\.md)$`)
)

// headings are the numbers of the numbered headings of levels 2 to 6 in md, outside
// fenced code blocks.
func headings(md string) map[string]bool {
	out := map[string]bool{}
	fence := ""
	for _, line := range strings.Split(md, "\n") {
		if m := fenceLine.FindStringSubmatch(line); m != nil {
			switch {
			case fence == "":
				fence = m[1]
				continue
			case m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(m[2]) == "":
				fence = ""
				continue
			}
		}
		if fence != "" {
			continue
		}
		if m := headingLine.FindStringSubmatch(line); m != nil {
			out[m[1]] = true
		}
	}
	return out
}

// checkRefs reports every section sign in src that does not name a heading of the
// design or of the brief. The word that says which document may end the line
// before, so comment markers are stripped and the lines joined.
func checkRefs(name, src string, design, brief map[string]bool) []string {
	var joined strings.Builder
	var starts []int // where each line begins in joined
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "//"); ok {
			line = rest
		} else {
			line = strings.TrimLeft(line, "#")
		}
		starts = append(starts, joined.Len())
		joined.WriteString(strings.TrimSpace(line))
		joined.WriteString(" ")
	}
	text := joined.String()

	var problems []string
	line := 0
	for at := 0; ; {
		i := strings.Index(text[at:], sign)
		if i < 0 {
			return problems
		}
		i += at
		at = i + len(sign)
		for line+1 < len(starts) && starts[line+1] <= i {
			line++
		}
		before := strings.TrimRight(text[:i], " ")
		num := sectionNumber.FindString(text[at:])
		doc, set := "", map[string]bool(nil)
		switch {
		case designBefore.MatchString(before):
			doc, set = "design", design
		case briefBefore.MatchString(before):
			doc, set = "brief", brief
		}
		var why string
		switch {
		case doc == "":
			why = "bare " + sign + num + ": say which document, or name the symbol"
		case num == "":
			why = doc + " " + sign + " has no number"
		case !set[num]:
			why = doc + " " + sign + num + " names no heading"
		default:
			continue
		}
		problems = append(problems, fmt.Sprintf("%s:%d: %s", name, line+1, why))
	}
}

func readHeadings(t *testing.T, doc string) map[string]bool {
	t.Helper()
	md, err := os.ReadFile(filepath.Join("..", "..", "docs", doc))
	if err != nil {
		t.Fatal(err)
	}
	set := headings(string(md))
	if len(set) == 0 {
		t.Fatalf("docs/%s has no numbered heading", doc)
	}
	return set
}

// TestSectionReferencesNameAHeading: code that cites a section of a document cites
// one that exists.
func TestSectionReferencesNameAHeading(t *testing.T) {
	design, brief := readHeadings(t, "v1-engine-core.md"), readHeadings(t, "v1-brief.md")
	for _, tree := range []string{"internal", "kit", "cmd"} {
		files := 0
		err := filepath.WalkDir(filepath.Join("..", "..", tree), func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && d.Name() == "__pycache__":
				return filepath.SkipDir
			case !d.Type().IsRegular():
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !utf8.Valid(src) {
				return nil
			}
			files++
			for _, p := range checkRefs(filepath.ToSlash(path), string(src), design, brief) {
				t.Error(p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if files == 0 {
			t.Fatalf("no file under %s", tree)
		}
	}
}

func TestCheckRefs(t *testing.T) {
	design := map[string]bool{"1": true, "4": true, "4.1": true}
	brief := map[string]bool{"6": true}
	for _, tc := range []struct {
		name, src string
		want      []string // one substring per problem
	}{
		{"design heading", "// (design {S}1)", nil},
		{"brief heading", "// (brief {S}6)", nil},
		{"no such heading", "// (design {S}99)", []string{"f.go:1: design {S}99 "}},
		{"no such subheading", "// (design {S}4.9)", []string{"design {S}4.9 "}},
		{"word on the previous line", "// (design\n// {S}1)", nil},
		{"path in a script comment", "# docs/v1-engine-core.md {S}1", nil},
		{"bare", "// see {S}1", []string{"bare"}},
		{"no number", "// design {S}", []string{"no number"}},
		{"brief number cited as design", "x\n// design {S}6", []string{"f.go:2: design {S}6 "}},
		{"part of a longer word", "// redesign {S}1", []string{"bare"}},
		{"empty", "", nil},
		{"two on one line", "// design {S}97 and brief {S}98", []string{"{S}97", "{S}98"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := checkRefs("f.go", strings.ReplaceAll(tc.src, "{S}", sign), design, brief)
			if len(got) != len(tc.want) {
				t.Fatalf("problems %q, want %d", got, len(tc.want))
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], strings.ReplaceAll(w, "{S}", sign)) {
					t.Errorf("problem %q does not say %q", got[i], w)
				}
			}
		})
	}
}

func TestHeadings(t *testing.T) {
	md := "## 1. A\ntext\n### 1.1 B\n`````\n```\n## 2. C\n```\n`````\n```\n# 2. C\n```\n## No number\n# 3. Title\n"
	got := headings(md)
	if len(got) != 2 || !got["1"] || !got["1.1"] {
		t.Errorf("headings %v, want 1 and 1.1", got)
	}
	if got := headings(""); len(got) != 0 {
		t.Errorf("headings of nothing: %v", got)
	}
}

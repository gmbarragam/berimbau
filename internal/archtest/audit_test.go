package archtest_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// orphanAudits returns the base names in files that named does not report as
// named, each once, in order of first appearance. named gets the base name, for
// example "x.tsv", and says whether some file outside .audit/ holds ".audit/x.tsv".
func orphanAudits(files []string, named func(base string) bool) []string {
	var out []string
	for _, f := range files {
		if !slices.Contains(out, f) && !named(f) {
			out = append(out, f)
		}
	}
	return out
}

// TestAuditFilesAreNamed: every .audit/*.tsv is named by a file outside .audit/,
// so no audit outlives the proposal or test that owns it.
func TestAuditFilesAreNamed(t *testing.T) {
	root := filepath.Join("..", "..")
	tsvs, err := filepath.Glob(filepath.Join(root, ".audit", "*.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == ".git" || d.Name() == ".audit" || d.Name() == ".berimbau"):
			return filepath.SkipDir
		case !d.Type().IsRegular():
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if utf8.Valid(src) {
			texts = append(texts, string(src))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var bases []string
	for _, p := range tsvs {
		bases = append(bases, filepath.Base(p))
	}
	named := func(base string) bool {
		for _, text := range texts {
			if strings.Contains(text, ".audit/"+base) {
				return true
			}
		}
		return false
	}
	for _, o := range orphanAudits(bases, named) {
		t.Errorf(".audit/%s is named by no file outside .audit/: delete it or name it", o)
	}
}

func TestOrphanAudits(t *testing.T) {
	// tree maps a file to its text; the caller of orphanAudits leaves .audit/ out.
	namedIn := func(texts ...string) func(string) bool {
		return func(base string) bool {
			for _, text := range texts {
				if strings.Contains(text, ".audit/"+base) {
					return true
				}
			}
			return false
		}
	}
	for _, tc := range []struct {
		name  string
		files []string
		texts []string
		want  []string
	}{
		{"none", nil, []string{"x"}, nil},
		{"named by a doc", []string{"a.tsv"}, []string{"see .audit/a.tsv"}, nil},
		{"named by nobody", []string{"a.tsv"}, []string{"nothing"}, []string{"a.tsv"}},
		{"two, one named", []string{"a.tsv", "b.tsv"}, []string{"see .audit/a.tsv"}, []string{"b.tsv"}},
		{"named only inside .audit", []string{"a.tsv", "b.tsv"}, nil, []string{"a.tsv", "b.tsv"}},
		{"prefix of another", []string{"a.tsv", "ba.tsv"}, []string{"see .audit/ba.tsv"}, []string{"a.tsv"}},
		{"duplicates", []string{"a.tsv", "a.tsv"}, nil, []string{"a.tsv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := orphanAudits(tc.files, namedIn(tc.texts...))
			if !slices.Equal(got, tc.want) {
				t.Errorf("orphans %q, want %q", got, tc.want)
			}
		})
	}
}

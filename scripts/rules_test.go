package scripts

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ruleRow is one body row of the rule table in AGENTS.md.
type ruleRow struct {
	rule  string
	tests []string // every Test identifier in the "enforced by" cell
}

var testName = regexp.MustCompile(`\bTest\w+`)

// ruleRows reads the table headed "| rule | enforced by |", up to its first line
// that does not start with "|".
func ruleRows(text string) []ruleRow {
	lines := strings.Split(text, "\n")
	head := slices.Index(lines, "| rule | enforced by |")
	if head < 0 || head+2 > len(lines) {
		return nil
	}
	var rows []ruleRow
	for _, line := range lines[head+2:] { // past the header and the separator
		if !strings.HasPrefix(line, "|") {
			break
		}
		rule, rest, _ := strings.Cut(line[1:], "|")
		enforced, _, _ := strings.Cut(rest, "|")
		rows = append(rows, ruleRow{strings.TrimSpace(rule), testName.FindAllString(enforced, -1)})
	}
	return rows
}

// testFuncs maps each top-level Test function declared under root to its directory,
// from root, leaving out the directories and files whose tests "go test ./..." never runs.
func testFuncs(t *testing.T, root string) map[string]string {
	t.Helper()
	funcs := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ignored := strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_")
		if d.IsDir() {
			if path != root && (ignored || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if ignored || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && testName.MatchString(fn.Name.Name) {
				funcs[fn.Name.Name] = filepath.ToSlash(dir)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return funcs
}

// ruleErrors says which rows are not held by a test that exists.
func ruleErrors(rows []ruleRow, funcs map[string]string) []string {
	if len(rows) == 0 {
		return []string{"no rows under | rule | enforced by |"}
	}
	var errs []string
	for _, row := range rows {
		if len(row.tests) == 0 {
			errs = append(errs, fmt.Sprintf("rule %q names no test", row.rule))
		}
		for _, name := range row.tests {
			if funcs[name] == "" {
				errs = append(errs, fmt.Sprintf("rule %q names %s, which no *_test.go declares", row.rule, name))
			}
		}
	}
	return errs
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Claude reads CLAUDE.md, the other agents AGENTS.md: one text, so the first only imports.
func TestClaudeMDPointsToAgentsMD(t *testing.T) {
	const want = "@AGENTS.md\n"
	if got := readRepoFile(t, "CLAUDE.md"); got != want {
		t.Errorf("CLAUDE.md is %q, want %q: the rules go in AGENTS.md", got, want)
	}
}

func TestEveryRuleNamesATest(t *testing.T) {
	for _, e := range ruleErrors(ruleRows(readRepoFile(t, "AGENTS.md")), testFuncs(t, "..")) {
		t.Errorf("AGENTS.md: %s", e)
	}
}

func TestTestFuncsLeavesOutWhatGoTestIgnores(t *testing.T) {
	root := t.TempDir()
	for path, name := range map[string]string{
		"pkg/a_test.go":          "TestRuns",
		"pkg/_a_test.go":         "TestUnderscoreFile",
		"pkg/.a_test.go":         "TestDotFile",
		"_old/a_test.go":         "TestUnderscoreDir",
		".old/a_test.go":         "TestDotDir",
		"pkg/testdata/a_test.go": "TestTestdata",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		src := "package p\n\nfunc " + name + "() {}\n"
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := slices.Sorted(maps.Keys(testFuncs(t, root)))
	if want := []string{"TestRuns"}; !slices.Equal(got, want) {
		t.Errorf("testFuncs = %q, want %q", got, want)
	}
}

func TestRuleErrors(t *testing.T) {
	const head = "| rule | enforced by |\n|---|---|\n"
	funcs := map[string]string{"TestA": "pkg", "TestB": "pkg"}
	cases := []struct {
		name string
		text string
		want []string // a part of each message, in order
	}{
		{"empty input", "", []string{"no rows"}},
		{"no body row", head, []string{"no rows"}},
		{"one test", head + "| r | `TestA` |\n", nil},
		{"two tests", head + "| r | `TestA`, `TestB` |\n", nil},
		{"one of two is gone", head + "| r | `TestA`, `TestGone` |\n", []string{"TestGone"}},
		{"longer than a test that exists", head + "| r | `TestAX` |\n", []string{"TestAX"}},
		{"review only", head + "| r | review |\n", []string{"names no test"}},
		{"test in the rule cell only", head + "| `TestA` | review |\n", []string{"names no test"}},
		{"two rows with one unknown name", head + "| r | `TestGone` |\n| s | `TestGone` |\n", []string{"TestGone", "TestGone"}},
		{"a later table is not rules", head + "| r | `TestA` |\n\n| x | y |\n|---|---|\n| z | `TestGone` |\n", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ruleErrors(ruleRows(c.text), funcs)
			if !slices.EqualFunc(got, c.want, strings.Contains) {
				t.Errorf("messages %q, want %q", got, c.want)
			}
		})
	}
}

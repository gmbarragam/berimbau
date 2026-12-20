package archtest_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// purePackages are the packages that do no I/O, each with exactly what it imports.
// An addition here is a decision: it must not let the package read a file, run a
// program, open a connection or reach the store by a call of its own. state takes an
// eventlog.History, so it reaches store transitively; the rule is on direct imports.
var purePackages = map[string][]string{
	"event": {"bytes", "encoding/hex", "encoding/json", "fmt", "path", "regexp", "slices", "strings",
		"unicode", "unicode/utf8", "berimbau/internal/ids", "berimbau/internal/stamp"},
	"page": {"cmp", "crypto/sha256", "encoding/hex", "encoding/json", "errors", "fmt", "reflect", "regexp", "strconv", "strings", "time",
		"unicode", "unicode/utf8", "berimbau/internal/event", "berimbau/internal/stamp"},
	"state": {"cmp", "encoding/json", "fmt", "slices", "strings",
		"berimbau/internal/event", "berimbau/internal/eventlog", "berimbau/internal/stamp"},
}

// badImports reports every import of the Go source src that allowed does not list.
func badImports(name, src string, allowed []string) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(allowed, path) {
			problems = append(problems, fmt.Sprintf("%s:%d: imports %s, which this pure package may not",
				name, fset.Position(imp.Pos()).Line, path))
		}
	}
	return problems, nil
}

func TestPurePackagesDoNoIO(t *testing.T) {
	for pkg, allowed := range purePackages {
		files, err := filepath.Glob(filepath.Join("..", pkg, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			problems, err := badImports(filepath.ToSlash(file), string(src), allowed)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range problems {
				t.Error(p)
			}
			checked++
		}
		if checked == 0 {
			t.Errorf("internal/%s has no non-test file", pkg)
		}
	}
}

func TestImportCheckRejects(t *testing.T) {
	for _, tc := range []struct {
		name, src string
		want      int
	}{
		{"os", "package state\nimport \"os\"\n", 1},
		{"os/exec", "package state\nimport \"os/exec\"\n", 1},
		{"net/http", "package state\nimport \"net/http\"\n", 1},
		{"aliased", "package state\nimport f \"os\"\n", 1},
		{"blank", "package state\nimport _ \"os\"\n", 1},
		{"no imports", "package state\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := badImports("x.go", tc.src, purePackages["state"])
			if err != nil || len(got) != tc.want {
				t.Errorf("problems %q, error %v; want %d problems", got, err, tc.want)
			}
		})
	}
	if _, err := badImports("x.go", "not Go", purePackages["state"]); err == nil {
		t.Error("source that does not parse passed")
	}
}

// TestBinaryLinksNoTestSupport: fakes and test helpers live in <owner>test packages
// (and testenv), none of which the binary links.
func TestBinaryLinksNoTestSupport(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./cmd/berimbau")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list printed no packages")
	}
	for _, p := range deps {
		if strings.HasPrefix(p, "berimbau/") && (strings.HasSuffix(p, "test") || p == "berimbau/internal/testenv") {
			t.Errorf("cmd/berimbau depends on the test support package %s", p)
		}
	}
}

// TestSuperviseNeverImportsTheStore: the supervisor of a run cannot reach the store,
// even through another package.
func TestSuperviseNeverImportsTheStore(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./internal/supervise")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) == 0 {
		t.Fatal("go list printed no packages")
	}
	for _, p := range deps {
		if p == "berimbau/internal/store" || strings.HasPrefix(p, "berimbau/internal/store/") || p == "berimbau/internal/eventlog" {
			t.Errorf("internal/supervise depends on %s", p)
		}
	}
}

package archtest_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// createTempAllowed are the places that may call os.CreateTemp: every other writer of
// a file in place goes through atomicfile.Write.
var createTempAllowed = []string{
	"internal/atomicfile/",
	"internal/contract/contract.go", // one-way write of a file it keeps open
	"internal/upgrade/",
	// the store's linkfile makes a temp file for a hard-link scheme, which is not a
	// replace-by-rename; stored-record packages are not changed for this rule
	"internal/store/",
}

// callsCreateTemp reports whether the Go source src calls os.CreateTemp, by whatever
// local name it imports os.
func callsCreateTemp(name, src string) (bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return false, err
	}
	local := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "os" {
			local = "os"
			if imp.Name != nil {
				local = imp.Name.Name
			}
		}
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "CreateTemp" {
			if id, ok := sel.X.(*ast.Ident); ok && local != "" && id.Name == local {
				found = true
			}
		}
		return !found
	})
	return found, nil
}

// createTempAllowedIn reports whether the slash path (from the repository root) may
// call os.CreateTemp.
func createTempAllowedIn(path string) bool {
	if strings.HasSuffix(path, "_test.go") {
		return true
	}
	for _, a := range createTempAllowed {
		if path == a || (strings.HasSuffix(a, "/") && strings.HasPrefix(path, a)) {
			return true
		}
	}
	return false
}

// createTempProblem is the message for a violation in path.
func createTempProblem(path string) string {
	return path + " calls os.CreateTemp: use atomicfile.Write"
}

func TestCreateTempOnlyInAtomicfile(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if createTempAllowedIn(rel) {
				return nil
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if hit, err := callsCreateTemp(rel, string(src)); err != nil {
				return err
			} else if hit {
				t.Error(createTempProblem(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestFindCreateTemp(t *testing.T) {
	for _, c := range []struct {
		name, src string
		want      bool
	}{
		{"call", "package p\nimport \"os\"\nfunc f() { os.CreateTemp(\"\", \"x\") }", true},
		{"none", "package p\nimport \"os\"\nfunc f() { os.Remove(\"x\") }", false},
		{"comment and string", "package p\n// os.CreateTemp\nvar s = \"os.CreateTemp\"", false},
		{"alias", "package p\nimport o \"os\"\nfunc f() { o.CreateTemp(\"\", \"x\") }", true},
		{"other package", "package p\nimport \"x/y\"\nfunc f() { y.CreateTemp() }", false},
	} {
		got, err := callsCreateTemp("p.go", c.src)
		if err != nil || got != c.want {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestCreateTempMessageAndAllowList(t *testing.T) {
	msg := createTempProblem("internal/cli/x.go")
	if !strings.Contains(msg, "internal/cli/x.go") || !strings.Contains(msg, "atomicfile.Write") {
		t.Errorf("message %q does not name the file and atomicfile.Write", msg)
	}
	for path, want := range map[string]bool{
		"internal/atomicfile/atomicfile.go":            true,
		"internal/contract/contract.go":                true,
		"internal/upgrade/upgrade.go":                  true,
		"internal/store/internal/linkfile/linkfile.go": true,
		"internal/cli/x_test.go":                       true,
		"cmd/berimbau/main_test.go":                    true,
		"internal/cli/x.go":                            false,
		"internal/contract/other.go":                   false,
		"internal/storex/x.go":                         false,
		"cmd/berimbau/main.go":                         false,
	} {
		if got := createTempAllowedIn(path); got != want {
			t.Errorf("%s allowed = %v, want %v", path, got, want)
		}
	}
}

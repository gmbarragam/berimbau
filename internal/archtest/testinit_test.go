// A test binary is re-executed (the engine tests start theirs as a supervisor), and
// every re-exec runs package initialization again. So no test file may start a
// process from init() or from a package-level var initializer.
//
// The limit: only calls written in the init body or the initializer are seen, not a
// helper called from there, a function held in a variable, or a dot import.
package archtest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const startInTest = "every re-exec of the test binary runs it again, so start the process inside a test or a helper that a test calls"

// starters are the calls that start a process, by import path.
var starters = map[string][]string{
	"os/exec": {"Command", "CommandContext"},
	"os":      {"StartProcess"},
	"syscall": {"ForkExec"},
}

// initExecs reports each call in the Go source src that starts a process while the
// package is initialized.
func initExecs(t *testing.T, name, src string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	imported := map[string]string{} // local name to import path
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		local := path.Base(p)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		imported[local] = p
	}

	var out []string
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false // runs only where it is called, which is the CallExpr below
		case *ast.CallExpr:
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.FuncLit:
				ast.Inspect(fun.Body, visit)
			case *ast.SelectorExpr:
				if id, ok := fun.X.(*ast.Ident); ok && slices.Contains(starters[imported[id.Name]], fun.Sel.Name) {
					out = append(out, fmt.Sprintf("%s:%d: %s.%s at package init: %s", name,
						fset.Position(n.Pos()).Line, path.Base(imported[id.Name]), fun.Sel.Name, startInTest))
				}
			}
		}
		return true
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" && d.Body != nil {
				ast.Inspect(d.Body, visit)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				for _, value := range spec.(*ast.ValueSpec).Values {
					ast.Inspect(value, visit)
				}
			}
		}
	}
	return out
}

// testFiles is the source of every _test.go file under root that the go tool
// compiles, by slash path, whether git knows the file or not.
func testFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		// The root is never skipped: the name of ../.. starts with a dot.
		if file != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
			d.IsDir() && (name == "testdata" || name == "vendor")) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNoProcessAtTestInit(t *testing.T) {
	found := testFiles(t, repo)
	for _, known := range []string{
		"cmd/berimbau/testenv_test.go",
		"internal/archtest/testinit_test.go",
		"kit/runner/testenv_test.go",
		"scripts/testenv_test.go",
	} {
		if _, ok := found[known]; !ok {
			t.Fatalf("the walk is blind: it did not see %s", known)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		for _, r := range initExecs(t, name, found[name]) {
			t.Error(r)
		}
	}
}

// wantReport is one report: its line and the call it names.
type wantReport struct {
	line int
	call string
}

func TestInitScanReports(t *testing.T) {
	const imports = "package p\nimport (\"context\"; \"os\"; \"os/exec\"; \"syscall\")\n" // lines 1 and 2
	for _, c := range []struct {
		name, src string
		want      []wantReport
	}{
		{"incident", `package engine_test

import (
	"os/exec"
	"syscall"
)

func init() {
	for i := 0; i < 4; i++ {
		cmd := exec.Command("timeout", "600", "sh", "-c", "while :; do sleep 1; done")
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		cmd.Start()
	}
}
`, []wantReport{{10, "exec.Command"}}},
		{"CommandContext", imports + "func init() {\n\texec.CommandContext(context.Background(), \"true\")\n}\n",
			[]wantReport{{4, "exec.CommandContext"}}},
		{"StartProcess", imports + "func init() {\n\tos.StartProcess(\"/bin/true\", nil, &os.ProcAttr{})\n}\n",
			[]wantReport{{4, "os.StartProcess"}}},
		{"ForkExec", imports + "func init() {\n\tsyscall.ForkExec(\"/bin/true\", nil, nil)\n}\n",
			[]wantReport{{4, "syscall.ForkExec"}}},
		{"var", imports + "var c = exec.Command(\"true\")\n", []wantReport{{3, "exec.Command"}}},
		{"grouped var", imports + "var (\n\ta = 1\n\tb, _ = exec.Command(\"true\").Output()\n)\n",
			[]wantReport{{5, "exec.Command"}}},
		{"called literal", imports + "var x = func() int { exec.Command(\"true\").Run(); return 0 }()\n",
			[]wantReport{{3, "exec.Command"}}},
		{"go literal", imports + "func init() {\n\tgo func() { exec.Command(\"true\").Start() }()\n}\n",
			[]wantReport{{4, "exec.Command"}}},
		{"alias", "package p\nimport x \"os/exec\"\nfunc init() {\n\tx.Command(\"true\")\n}\n",
			[]wantReport{{4, "exec.Command"}}},
		{"two inits", imports + "func init() {\n\texec.Command(\"true\")\n}\nfunc init() {\n\texec.Command(\"true\")\n}\n",
			[]wantReport{{4, "exec.Command"}, {7, "exec.Command"}}},
	} {
		var want []string
		for _, w := range c.want {
			want = append(want, fmt.Sprintf("internal/engine/x_test.go:%d: %s at package init: %s", w.line, w.call, startInTest))
		}
		if got := initExecs(t, "internal/engine/x_test.go", c.src); !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", c.name, got, want)
		}
	}
}

func TestInitScanAllows(t *testing.T) {
	const imports = "package p\nimport (\"os/exec\"; \"sync\")\n"
	for name, src := range map[string]string{
		"test and helper": imports + "func TestX() { exec.Command(\"true\") }\nfunc start() { exec.Command(\"true\") }\n",
		"method":          imports + "type T struct{}\nfunc (T) init() { exec.Command(\"true\") }\n",
		"stored literal":  imports + "var f = func() { exec.Command(\"true\") }\n",
		"assigned in init": imports + "var f func()\n" +
			"func init() {\n\tf = func() { exec.Command(\"true\") }\n}\n",
		"passed on": imports + "var v = sync.OnceValue(func() error { return exec.Command(\"true\").Run() })\n",
		"local var": imports + "func f() {\n\tvar c = exec.Command(\"true\")\n\t_ = c\n}\n",
		"comment and string": imports + "func init() {\n\t// exec.Command(\"true\")\n}\n" +
			"var s = `exec.Command(\"true\")`\n",
		"LookPath":      imports + "var git, _ = exec.LookPath(\"git\")\n",
		"other package": "package p\nimport \"example.com/x/exec\"\nfunc init() { exec.Command(\"true\") }\n",
		"empty":         "package p\n",
	} {
		if got := initExecs(t, "x_test.go", src); len(got) != 0 {
			t.Errorf("%s: got %q, want none", name, got)
		}
	}
}

func TestInitScanWalksTestFiles(t *testing.T) {
	// The root starts with a dot, and is read all the same.
	dir := filepath.Join(t.TempDir(), ".root")
	const src = "package p\nimport \"os/exec\"\nvar c = exec.Command(\"true\")\n"
	for _, name := range []string{
		"a/x_test.go", "a/x.go", "a/testdata/y_test.go", ".hidden/z_test.go", "_skip/w_test.go",
		"vendor/v_test.go", "a/.u_test.go", "a/_u_test.go",
	} {
		plant(t, dir, name, src)
	}
	if got, want := testFiles(t, dir), map[string]string{"a/x_test.go": src}; !maps.Equal(got, want) {
		t.Errorf("testFiles = %q, want %q", got, want)
	}
}

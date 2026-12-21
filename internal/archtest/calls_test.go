// These scans parse the Go files under internal/ and cmd/, so a comment or a
// string that names a call is not one. Tooling under scripts/ is not read. They
// see the call as written: a function held in a variable is not followed.
package archtest_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// production is every non-test Go file under internal/ and cmd/, by its
// slash path from the repository root.
func production(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, top := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repo, top), func(full string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(full, ".go") || strings.HasSuffix(full, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(full)
			if err != nil {
				return err
			}
			name, err := filepath.Rel(repo, full)
			out[filepath.ToSlash(name)] = string(src)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// calls is every call in src, with the source text of what is called and of its
// arguments.
func calls(t *testing.T, name, src string, visit func(line int, fun ast.Expr, args []ast.Expr)) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			visit(fset.Position(c.Pos()).Line, c.Fun, c.Args)
		}
		return true
	})
}

const updateFile = "internal/engine/update.go"

// fastForwards is the calls of a FastForward method in src: how many, and a
// report for each outside update.go.
func fastForwards(t *testing.T, name, src string) (found int, reports []string) {
	t.Helper()
	calls(t, name, src, func(line int, fun ast.Expr, _ []ast.Expr) {
		if s, ok := fun.(*ast.SelectorExpr); ok && s.Sel.Name == "FastForward" {
			found++
			if name != updateFile {
				reports = append(reports, fmt.Sprintf("%s:%d: only a person's `update` moves the board: call FastForward from %s alone", name, line, updateFile))
			}
		}
	})
	return found, reports
}

func TestOnlyUpdateFastForwards(t *testing.T) {
	total := 0
	for name, src := range production(t) {
		n, reports := fastForwards(t, name, src)
		total += n
		for _, r := range reports {
			t.Error(r)
		}
	}
	if total == 0 {
		t.Fatal("found no call of FastForward: the scan sees nothing")
	}
}

func TestScanReportsFastForward(t *testing.T) {
	call := "package p\nfunc f() { repo.FastForward(ctx) }\n"
	if n, got := fastForwards(t, "internal/engine/tick.go", call); n != 1 || len(got) != 1 || !strings.HasPrefix(got[0], "internal/engine/tick.go:2: ") {
		t.Errorf("a call in another file: %d calls, reports %q", n, got)
	}
	if n, got := fastForwards(t, updateFile, call); n != 1 || len(got) != 0 {
		t.Errorf("a call in update.go: %d calls, reports %q", n, got)
	}
	for name, src := range map[string]string{
		"internal/flow/flow.go":            "package flow\ntype Repo interface{ FastForward(ctx int) error }\n",
		"internal/flow/gitrepo/gitrepo.go": "package gitrepo\n// FastForward(ctx) moves the branch.\nfunc (r *Repo) FastForward(ctx int) error { return nil }\n",
	} {
		if n, got := fastForwards(t, name, src); n != 0 || len(got) != 0 {
			t.Errorf("%s: %d calls, reports %q, want none", name, n, got)
		}
	}
}

// selfSignal is the file that may signal its own process, and only that.
const selfSignal = "internal/cli/session.go"

// signals reports each call in src that signals a process, unless name may:
// internal/proc, internal/supervise, and session.go on os.Getpid().
func signals(t *testing.T, name, src string) []string {
	t.Helper()
	if slices.Contains([]string{"internal/proc", "internal/supervise"}, path.Dir(name)) {
		return nil
	}
	var out []string
	calls(t, name, src, func(line int, fun ast.Expr, args []ast.Expr) {
		s, ok := fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		var what string
		switch x := s.X.(type) {
		case *ast.Ident:
			if x.Name == "syscall" && (s.Sel.Name == "Kill" || s.Sel.Name == "Tgkill") {
				what = "syscall." + s.Sel.Name
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "Process" && (s.Sel.Name == "Signal" || s.Sel.Name == "Kill") {
				what = "Process." + s.Sel.Name
			}
		}
		if what == "" || name == selfSignal && len(args) > 0 && isGetpid(args[0]) {
			return
		}
		out = append(out, fmt.Sprintf("%s:%d: %s: signal through internal/proc (KillGroup guards against pid reuse) or internal/supervise", name, line, what))
	})
	return out
}

func isGetpid(e ast.Expr) bool {
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := s.X.(*ast.Ident)
	return ok && x.Name == "os" && s.Sel.Name == "Getpid"
}

func TestOnlyProcAndSuperviseSignal(t *testing.T) {
	files := production(t)
	for name, src := range files {
		for _, r := range signals(t, name, src) {
			t.Error(r)
		}
	}
	// The scan is blind if it sees no signal where they are known to be.
	for _, name := range []string{"internal/proc/proc.go", "internal/supervise/supervise.go"} {
		if len(signals(t, "elsewhere/x.go", files[name])) == 0 {
			t.Errorf("found no signal in %s: the scan sees nothing", name)
		}
	}
}

func TestScanReportsSignals(t *testing.T) {
	wrap := func(stmt string) string { return "package p\nfunc f() { " + stmt + " }\n" }
	for _, stmt := range []string{
		"syscall.Kill(pid, 0)",
		"syscall.Tgkill(a, b, c)",
		"cmd.Process.Signal(sig)",
		"cmd.Process.Kill()",
	} {
		if got := signals(t, "internal/engine/tick.go", wrap(stmt)); len(got) != 1 {
			t.Errorf("%s in the engine: %q, want one report", stmt, got)
		}
	}
	if got := signals(t, selfSignal, wrap("syscall.Kill(pid, 0)")); len(got) != 1 {
		t.Errorf("a kill of another pid in session.go: %q, want one report", got)
	}
	for name, src := range map[string]string{
		"internal/engine/a.go": "package p\n// syscall.Kill(pid, 0)\nvar s = \"syscall.Kill(pid, 0)\"\n",
		"internal/proc/a.go":   wrap("syscall.Kill(pid, 0)"),
		selfSignal:             wrap("syscall.Kill(os.Getpid(), sig)"),
	} {
		if got := signals(t, name, src); len(got) != 0 {
			t.Errorf("%s: %q, want none", name, got)
		}
	}
}

// looseContexts reports each call of context.Background or context.TODO in src.
func looseContexts(t *testing.T, name, src string) (found int, reports []string) {
	t.Helper()
	calls(t, name, src, func(line int, fun ast.Expr, _ []ast.Expr) {
		s, ok := fun.(*ast.SelectorExpr)
		if !ok {
			return
		}
		if x, ok := s.X.(*ast.Ident); !ok || x.Name != "context" || s.Sel.Name != "Background" && s.Sel.Name != "TODO" {
			return
		}
		found++
		reports = append(reports, fmt.Sprintf("%s:%d: context.%s: take the command's ctx, so its work is under the command in a trace", name, line, s.Sel.Name))
	})
	return found, reports
}

func TestOnlyMainMakesAContext(t *testing.T) {
	const main = "internal/cli/cli.go"
	for name, src := range production(t) {
		if path.Dir(name) != "internal/cli" {
			continue
		}
		n, reports := looseContexts(t, name, src)
		if name == main && n == 1 {
			continue // Main's own
		}
		if name == main && n == 0 {
			t.Error("found no context.Background in cli.go: the scan sees nothing")
		}
		for _, r := range reports {
			t.Error(r)
		}
	}
}

// renames reports each os.Rename in src, unless name may: atomicfile, which syncs the
// file first, and steer.go, whose message the store keeps until a run read it.
func renames(t *testing.T, name, src string) (found int, reports []string) {
	t.Helper()
	calls(t, name, src, func(line int, fun ast.Expr, _ []ast.Expr) {
		s, ok := fun.(*ast.SelectorExpr)
		if !ok || s.Sel.Name != "Rename" {
			return
		}
		if x, ok := s.X.(*ast.Ident); !ok || x.Name != "os" {
			return
		}
		found++
		if name != "internal/atomicfile/atomicfile.go" && name != "internal/engine/steer.go" {
			reports = append(reports, fmt.Sprintf("%s:%d: os.Rename: use atomicfile.Replace, which puts the content on the disk first", name, line))
		}
	})
	return found, reports
}

func TestOnlyAtomicfileRenames(t *testing.T) {
	total := 0
	for name, src := range production(t) {
		n, reports := renames(t, name, src)
		total += n
		for _, r := range reports {
			t.Error(r)
		}
	}
	if total == 0 {
		t.Fatal("found no os.Rename: the scan sees nothing")
	}
}

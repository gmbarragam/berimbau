package stamp_test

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

// wallClockUses is every place that may read the time inside a stamp.Wall, as
// file:function (Type.method for a method), with why that is right. Display needs no
// entry: it goes through Format.
var wallClockUses = map[string]string{
	"internal/cli/status.go:stateAge":          "the age of a card's state, shown and kept to a day by --done, never ordered",
	"internal/contract/contract.go:WallMs":     "duration fallback without duration_ms, clamped at 0",
	"internal/engine/decide.go:lifeOf":         "launch_by fallback for a spec.json without launch_by_mono",
	"internal/engine/decide.go:agentRun":       "the deadline backstop; no stored monotonic deadline exists",
	"internal/engine/decide.go:finishOutcome":  "fallback for an exit.json without duration_ms",
	"internal/supervise/supervise.go:Main":     "launch_by fallback for a spec.json without launch_by_mono",
	"internal/engine/reserve.go:recordWaiting": "reserve_after is a wall-clock wait across ticks",
	"internal/engine/reserve.go:reserves":      "reserve_after is a wall-clock wait across ticks",
	"internal/otel/spans.go:at":                "the start and end of a span, shown by a trace viewer and never ordered by berimbau",
	"internal/stats/stats.go:Window.Has":       "window membership: the one use that compares a stored stamp to the clock",
}

// recordDirs hold the types that are stored.
var recordDirs = []string{"internal/event", "internal/contract", "internal/state", "internal/eventlog"}

const (
	unlisted = "WallClock() outside the allowlist: do not order or compare stored wall-clock stamps; " +
		"order by event id, or by proc.Instant (proc.Now, Instant.Reached); to display use Format"
	timeField = "a stored stamp is stamp.Wall, not time.Time"
)

// checkWallClock reports each .WallClock in src outside the functions allow lists,
// and marks in used the entries src needs. name is relative to the module root.
func checkWallClock(name string, src []byte, allow map[string]string, used map[string]bool) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range f.Decls {
		key := name + ":" + funcName(d)
		ast.Inspect(d, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "WallClock" {
				if _, ok := allow[key]; ok {
					used[key] = true
				} else {
					out = append(out, fmt.Sprintf("%s: %s", fset.Position(s.Sel.Pos()), unlisted))
				}
			}
			return true
		})
	}
	return out, nil
}

// funcName is the function d declares, "" when it declares none.
func funcName(d ast.Decl) string {
	fn, ok := d.(*ast.FuncDecl)
	if !ok {
		return ""
	}
	if fn.Recv == nil {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if p, ok := recv.(*ast.StarExpr); ok {
		recv = p.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return "?." + fn.Name.Name
}

func stale(allow map[string]string, used map[string]bool) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(allow)) {
		if !used[key] {
			out = append(out, key+": stale allowlist entry: it has no WallClock(); remove it")
		}
	}
	return out
}

// checkStoredStamps reports each struct field of src typed time.Time or *time.Time.
func checkStoredStamps(name string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	pkg := ""
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "time" {
			pkg = "time"
			if im.Name != nil {
				pkg = im.Name.Name
			}
		}
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, field := range st.Fields.List {
			typ := field.Type
			if p, ok := typ.(*ast.StarExpr); ok {
				typ = p.X
			}
			if s, ok := typ.(*ast.SelectorExpr); ok && s.Sel.Name == "Time" {
				if x, ok := s.X.(*ast.Ident); ok && x.Name == pkg {
					out = append(out, fmt.Sprintf("%s: %s", fset.Position(field.Pos()), timeField))
				}
			}
		}
		return true
	})
	return out, nil
}

// sources is every non-test .go file of the module, by path from its root.
func sources(t *testing.T) map[string][]byte {
	t.Helper()
	root := os.DirFS(filepath.Join("..", ".."))
	out := map[string][]byte{}
	err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && p != "." && (d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")):
			return fs.SkipDir
		case d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go"):
			return nil
		}
		out[p], err = fs.ReadFile(root, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWallClockUsesAreListed(t *testing.T) {
	used := map[string]bool{}
	for name, src := range sources(t) {
		problems, err := checkWallClock(name, src, wallClockUses, used)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			t.Error(p)
		}
	}
	for _, p := range stale(wallClockUses, used) {
		t.Error(p)
	}
}

func TestStoredStampsAreWall(t *testing.T) {
	seen := map[string]bool{}
	for name, src := range sources(t) {
		if !slices.Contains(recordDirs, path.Dir(name)) {
			continue
		}
		seen[path.Dir(name)] = true
		problems, err := checkStoredStamps(name, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			t.Error(p)
		}
	}
	if len(seen) != len(recordDirs) {
		t.Fatalf("read %v, want each of %v", seen, recordDirs)
	}
}

func TestGuardReportsUnlistedUse(t *testing.T) {
	const src = `package p
func f(x stamp.Wall) { _ = x.WallClock() }
func g(x stamp.Wall) { read := x.WallClock; _ = read }
type T struct{}
func (*T) f(x stamp.Wall) { _ = x.WallClock() }
var v = stamp.Wall.WallClock
`
	used := map[string]bool{}
	got, err := checkWallClock("p.go", []byte(src), nil, used)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("reported %d uses, want 4: %q", len(got), got)
	}
	for i, line := range []string{"p.go:2:", "p.go:3:", "p.go:5:", "p.go:6:"} {
		for _, want := range []string{line, "event id", "proc.Instant"} {
			if !strings.Contains(got[i], want) {
				t.Errorf("report %q lacks %q", got[i], want)
			}
		}
	}
	allow := map[string]string{"p.go:f": "why", "p.go:g": "why", "p.go:T.f": "why", "p.go:": "why"}
	got, err = checkWallClock("p.go", []byte(src), allow, used)
	if err != nil || len(got) != 0 {
		t.Fatalf("listed uses: %q, %v", got, err)
	}
	if s := stale(allow, used); len(s) != 0 {
		t.Fatalf("stale = %q", s)
	}
}

func TestGuardReportsStaleEntry(t *testing.T) {
	allow := map[string]string{"p.go:f": "why", "p.go:gone": "why"}
	used := map[string]bool{}
	if _, err := checkWallClock("p.go", []byte("package p\nfunc f(x stamp.Wall) { x.WallClock() }\n"), allow, used); err != nil {
		t.Fatal(err)
	}
	if s := stale(allow, used); len(s) != 1 || !strings.HasPrefix(s[0], "p.go:gone: stale") {
		t.Fatalf("stale = %q, want the entry p.go:gone", s)
	}
}

func TestGuardReportsTimeField(t *testing.T) {
	const src = `package p
import clock "time"
type R struct {
	A clock.Time
	B *clock.Time
	C stamp.Wall
	D clock.Duration
}
`
	got, err := checkStoredStamps("p.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !strings.HasPrefix(got[0], "p.go:4:") || !strings.HasPrefix(got[1], "p.go:5:") ||
		!strings.Contains(got[0], timeField) {
		t.Fatalf("reported %q, want the fields A and B", got)
	}
}

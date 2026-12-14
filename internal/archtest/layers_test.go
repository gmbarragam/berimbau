package archtest_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"berimbau/internal/archtest"
)

// module is the module's path, and the import path of the package at its root, "." in
// the map.
const module = "berimbau"

// upwardAllowed is every import that may go up, from and to as in the map, with why.
var upwardAllowed = map[[2]string]string{}

// findPackages maps every directory under root that holds a .go file to what its
// non-test files import from this module, as paths like those of the map. It reads the
// files itself, so those of every GOOS count.
func findPackages(root string) (map[string][]string, error) {
	found := map[string][]string{}
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if file != root && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		imports := found[pkg]
		if !strings.HasSuffix(name, "_test.go") {
			f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if path == module {
					imports = append(imports, ".")
				} else if to, ok := strings.CutPrefix(path, module+"/"); ok {
					imports = append(imports, to)
				}
			}
		}
		slices.Sort(imports)
		found[pkg] = slices.Compact(imports)
		return nil
	})
	return found, err
}

// mapProblems reports where layers and the packages found disagree.
func mapProblems(layers []archtest.Layer, found map[string][]string) []string {
	if len(found) == 0 {
		return []string{"found no package: the walk is broken"}
	}
	var problems []string
	listed := map[string]bool{}
	for _, l := range layers {
		for _, p := range l.Packages {
			if listed[p.Path] {
				problems = append(problems, p.Path+" is listed twice")
				continue
			}
			listed[p.Path] = true
			if _, ok := found[p.Path]; !ok {
				problems = append(problems, p.Path+" is listed and holds no Go file")
			}
			if strings.TrimSpace(p.Says) == "" {
				problems = append(problems, p.Path+" has no sentence")
			}
		}
	}
	for _, pkg := range slices.Sorted(maps.Keys(found)) {
		if !listed[pkg] {
			problems = append(problems, pkg+" is not in the layer map, internal/archtest/layers.go")
		}
	}
	return problems
}

// directionProblems reports every import that goes up or to a package the map does not
// list, and every entry of allowed that excuses nothing or gives no reason. An importer
// the map does not list is mapProblems' to report.
func directionProblems(layers []archtest.Layer, found map[string][]string, allowed map[[2]string]string) []string {
	level := map[string]int{}
	for i, l := range layers {
		for _, p := range l.Packages {
			level[p.Path] = i
		}
	}
	var problems []string
	used := map[[2]string]bool{}
	for _, from := range slices.Sorted(maps.Keys(found)) {
		above, ok := level[from]
		if !ok {
			continue
		}
		for _, to := range found[from] {
			target, ok := level[to]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s imports %s, which the layer map does not list", from, to))
				continue
			}
			if target <= above {
				continue
			}
			key := [2]string{from, to}
			if _, excused := allowed[key]; excused {
				used[key] = true
				continue
			}
			problems = append(problems, fmt.Sprintf("%s (layer %s) imports %s (layer %s), which is above it",
				from, layers[above].Name, to, layers[target].Name))
		}
	}
	for key, reason := range allowed {
		if !used[key] {
			problems = append(problems, fmt.Sprintf("upwardAllowed: %s does not import %s upward: the entry is stale, remove it", key[0], key[1]))
		} else if strings.TrimSpace(reason) == "" {
			problems = append(problems, fmt.Sprintf("upwardAllowed: %s to %s has no reason", key[0], key[1]))
		}
	}
	slices.Sort(problems)
	return problems
}

// repoPackages is findPackages of this repository. It fails when the walk saw no package
// or no import within the module, which would pass any rule.
func repoPackages(t *testing.T) map[string][]string {
	t.Helper()
	found, err := findPackages(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	imports := 0
	for _, to := range found {
		imports += len(to)
	}
	if len(found) == 0 || imports == 0 {
		t.Fatalf("found %d packages and %d imports of %s: the walk is broken", len(found), imports, module)
	}
	return found
}

func TestEveryPackageIsInTheMap(t *testing.T) {
	for _, p := range mapProblems(archtest.Layers, repoPackages(t)) {
		t.Error(p)
	}
}

func TestImportsOnlyGoDown(t *testing.T) {
	for _, p := range directionProblems(archtest.Layers, repoPackages(t), upwardAllowed) {
		t.Error(p)
	}
}

// oneNaming requires no problem when want is nil, else exactly one that holds every
// string of want.
func oneNaming(t *testing.T, got []string, want []string) {
	t.Helper()
	if want == nil {
		if len(got) != 0 {
			t.Errorf("problems %q, want none", got)
		}
		return
	}
	if len(got) != 1 {
		t.Fatalf("problems %q, want one", got)
	}
	for _, w := range want {
		if !strings.Contains(got[0], w) {
			t.Errorf("problem %q does not name %q", got[0], w)
		}
	}
}

var fixtureLayers = []archtest.Layer{
	{Name: "low", Packages: []archtest.Package{{Path: "a", Says: "A."}, {Path: "b", Says: "B."}}},
	{Name: "high", Packages: []archtest.Package{{Path: "c", Says: "C."}}},
}

func TestMapCheckReports(t *testing.T) {
	all := map[string][]string{"a": nil, "b": nil, "c": nil}
	with := func(top ...archtest.Package) []archtest.Layer {
		return []archtest.Layer{fixtureLayers[0], {Name: "high", Packages: top}}
	}
	c := archtest.Package{Path: "c", Says: "C."}
	for _, tc := range []struct {
		name   string
		layers []archtest.Layer
		found  map[string][]string
		want   []string
	}{
		{"equal", fixtureLayers, all, nil},
		{"unlisted", fixtureLayers, map[string][]string{"a": nil, "b": nil, "c": nil, "new": nil}, []string{"new is not in"}},
		{"gone", fixtureLayers, map[string][]string{"a": nil, "b": nil}, []string{"c is listed and holds no Go file"}},
		{"twice", with(c, archtest.Package{Path: "a", Says: "A."}), all, []string{"a is listed twice"}},
		{"no sentence", with(archtest.Package{Path: "c", Says: " "}), all, []string{"c has no sentence"}},
		{"nothing found", nil, map[string][]string{}, []string{"found no package"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oneNaming(t, mapProblems(tc.layers, tc.found), tc.want)
		})
	}
}

func TestDirectionCheckReports(t *testing.T) {
	up := map[[2]string]string{{"a", "c"}: "a fixture"}
	for _, tc := range []struct {
		name    string
		found   map[string][]string
		allowed map[[2]string]string
		want    []string
	}{
		{"lower layer", map[string][]string{"c": {"a"}}, nil, nil},
		{"same layer", map[string][]string{"a": {"b"}}, nil, nil},
		{"higher layer", map[string][]string{"a": {"c"}}, nil, []string{"a (layer low)", "c (layer high)"}},
		{"excused", map[string][]string{"a": {"c"}}, up, nil},
		{"stale exception", map[string][]string{"a": {"b"}}, up, []string{"a does not import c", "stale"}},
		{"no reason", map[string][]string{"a": {"c"}}, map[[2]string]string{{"a", "c"}: ""}, []string{"a to c has no reason"}},
		{"unlisted import", map[string][]string{"a": {"new"}}, nil, []string{"a imports new"}},
		{"standard library", map[string][]string{"a": nil}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oneNaming(t, directionProblems(fixtureLayers, tc.found, tc.allowed), tc.want)
		})
	}
}

func TestPackageWalk(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a/a.go", "package a\nimport (\n\t\"os\"\n\t\"berimbau/b\"\n)\n")
	write("a/a_darwin.go", "package a\nimport \"berimbau/darwin\"\n")
	write("root.go", "package berimbau\n")
	write("uses/u.go", "package uses\nimport \"berimbau\"\n")
	write("only/x_test.go", "package only_test\nimport \"berimbau/a\"\n")
	for _, skipped := range []string{"a/testdata/t", ".claude/worktrees/w", "_x"} {
		write(skipped+"/s.go", "package s\n")
	}
	write("notes/readme.md", "no Go here\n")

	found, err := findPackages(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{".": nil, "a": {"b", "darwin"}, "only": nil, "uses": {"."}}
	if !maps.EqualFunc(found, want, slices.Equal[[]string]) {
		t.Errorf("found %q, want %q", found, want)
	}

	write("broken/b.go", "not Go")
	if _, err := findPackages(dir); err == nil {
		t.Error("a file that does not parse passed")
	}
}

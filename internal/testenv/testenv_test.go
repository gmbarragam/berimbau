package testenv

import (
	"encoding/json"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// helperOut names the file TestHelperWritesItsEnvironment writes. It has no BERIMBAU_
// prefix, so the scrub under test leaves it alone.
const helperOut = "TESTENV_HELPER_OUT"

// TestHelperWritesItsEnvironment is not a test: the tests below re-execute the binary
// to run it, and read what init left in that process.
func TestHelperWritesItsEnvironment(t *testing.T) {
	out := os.Getenv(helperOut)
	if out == "" {
		t.Skip("a helper process of the tests in this file")
	}
	data, err := json.Marshal(os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// reexecute starts this test binary with env and returns the environment it saw.
func reexecute(t *testing.T, env []string) map[string]string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "env.json")
	cmd := exec.Command(self(t), "-test.run=^TestHelperWritesItsEnvironment$")
	cmd.Env = append(env, helperOut+"="+out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper: %v\n%s", err, output)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var environ []string
	if err := json.Unmarshal(data, &environ); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, kv := range environ {
		name, value, _ := strings.Cut(kv, "=")
		seen[name] = value
	}
	return seen
}

func self(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// unmarked is this process's environment as a caller of go test would have it.
func unmarked() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, marker+"=") })
}

func TestInheritedVariablesAreGone(t *testing.T) {
	seen := reexecute(t, append(unmarked(),
		"BERIMBAU_CONTRACT=1", "BERIMBAU_MADE_UP=x", "BERIMBAU_EMPTY=", "OTHER_BERIMBAU=keep"))
	left := map[string]string{}
	for name, value := range seen {
		if strings.HasPrefix(name, prefix) {
			left[name] = value
		}
	}
	if want := map[string]string{marker: self(t)}; !maps.Equal(left, want) {
		t.Errorf("the helper sees %v, want only %v", left, want)
	}
	if got := seen["OTHER_BERIMBAU"]; got != "keep" {
		t.Errorf("OTHER_BERIMBAU=%q, want keep", got)
	}
}

func TestReexecutedHelperKeepsWhatItsParentSet(t *testing.T) {
	seen := reexecute(t, append(os.Environ(), "BERIMBAU_CONFIG=/x"))
	if got := seen["BERIMBAU_CONFIG"]; got != "/x" {
		t.Errorf("BERIMBAU_CONFIG=%q, want /x", got)
	}
}

func TestAnotherBinarysMarkerDoesNotStopTheScrub(t *testing.T) {
	seen := reexecute(t, append(unmarked(), marker+"=/some/other.test", "BERIMBAU_CONTRACT=1"))
	if got, ok := seen["BERIMBAU_CONTRACT"]; ok {
		t.Errorf("BERIMBAU_CONTRACT=%q survived another binary's marker", got)
	}
}

const (
	importPath = "berimbau/internal/testenv"
	fileName   = "testenv_test.go"
)

// unguarded walks the module at root and returns how many directories have tests, and a
// problem for each of them that does not import this package as the rule says. It skips
// the directories that go ./... skips.
func unguarded(root string) (dirs int, problems []string, err error) {
	tested := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		ignored := strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
		if d.IsDir() {
			if path != root && (ignored || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !ignored && strings.HasSuffix(name, "_test.go") {
			tested[filepath.Dir(path)] = true
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	for _, dir := range slices.Sorted(maps.Keys(tested)) {
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return 0, nil, err
		}
		if filepath.ToSlash(rel) == "internal/testenv" {
			continue // its tests are the package
		}
		dirs++
		if wrong := checkFile(filepath.Join(dir, fileName)); wrong != "" {
			problems = append(problems, fmt.Sprintf("%s: %s: add %s with `import _ %q` and no build constraint",
				filepath.ToSlash(rel), wrong, fileName, importPath))
		}
	}
	return dirs, problems, nil
}

// checkFile says what is wrong with a testenv_test.go, or "".
func checkFile(path string) string {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return err.Error()
	}
	for _, group := range f.Comments {
		for _, c := range group.List {
			if c.Pos() < f.Package && constraint.IsGoBuild(c.Text) {
				return fileName + " has a build constraint"
			}
		}
	}
	for _, spec := range f.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err == nil && p == importPath {
			return ""
		}
	}
	return fileName + " does not import " + importPath
}

func TestEveryTestDirectoryImportsTestenv(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("the module root: %v", err)
	}
	dirs, problems, err := unguarded(root)
	if err != nil {
		t.Fatal(err)
	}
	if dirs == 0 {
		t.Fatal("the walk found no directory with tests")
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestGuardReportsDirectoriesWithoutTheImport(t *testing.T) {
	const (
		tests = "package p\n"
		good  = "package p\n\nimport _ \"berimbau/internal/testenv\"\n"
	)
	root := t.TempDir()
	for path, content := range map[string]string{
		"nofile/a_test.go":            tests,
		"noimport/a_test.go":          tests,
		"noimport/testenv_test.go":    "package p\n\nimport _ \"os\"\n",
		"constrained/a_test.go":       tests,
		"constrained/testenv_test.go": "//go:build linux\n\n" + good,
		"good/a_test.go":              tests,
		"good/testenv_test.go":        good,
		"notests/a.go":                tests,
		".hidden/p/a_test.go":         tests,
		"_skipped/a_test.go":          tests,
		"good/testdata/a_test.go":     tests,
	} {
		path = filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dirs, problems, err := unguarded(root)
	if err != nil {
		t.Fatal(err)
	}
	if dirs != 4 {
		t.Errorf("%d directories with tests, want 4", dirs)
	}
	var reported []string
	for _, p := range problems {
		dir, _, _ := strings.Cut(p, ":")
		reported = append(reported, dir)
		if !strings.Contains(p, "add testenv_test.go") {
			t.Errorf("the problem does not name the file to add: %s", p)
		}
	}
	if want := []string{"constrained", "nofile", "noimport"}; !slices.Equal(reported, want) {
		t.Errorf("reported %q, want %q", reported, want)
	}
}

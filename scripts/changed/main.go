// Command changed tests the packages that differ from origin/main and the packages that
// import them, with Go's test cache, after gofmt -l on the changed files. It is for use while
// working; it is not the gate.
//
//	go run ./scripts/changed
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// uncached holds the directories of the Makefile's UNCACHED_PKGS: Go's test cache cannot
// judge them.
var uncached = []string{"kit/runner", "internal/store/aimemory"}

// pkg is what "go list -json" says about a package.
type pkg struct {
	ImportPath, Dir                    string // Dir is relative to the module root, slashes, once loaded
	Imports, TestImports, XTestImports []string
	Module                             struct{ Path string }
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: changed (it takes no argument)")
		return 2
	}
	root, files, err := changedFiles()
	if err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		return 1
	}
	pkgs, err := list(root)
	if err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		return 1
	}
	selected, unmatched := affected(pkgs, files)
	if len(selected) == 0 {
		fmt.Fprintln(stdout, "changed: no package differs from origin/main")
	} else {
		fmt.Fprintf(stdout, "changed: %d packages differ from origin/main or import one that does:\n", len(selected))
		for _, p := range selected {
			fmt.Fprintln(stdout, p)
		}
	}
	for _, f := range unmatched {
		fmt.Fprintf(stdout, "changed: no package for %s\n", f)
	}

	var cached, apart []string
	for _, p := range pkgs {
		switch {
		case !slices.Contains(selected, p.ImportPath):
		case slices.Contains(uncached, p.Dir):
			apart = append(apart, p.ImportPath)
		default:
			cached = append(cached, p.ImportPath)
		}
	}
	code := 0
	unformatted, err := gofmtList(root, files)
	if err != nil {
		fmt.Fprintln(stderr, "changed:", err)
		code = 1
	} else if unformatted != "" {
		fmt.Fprintf(stdout, "changed: these files are not formatted (run gofmt -w on them):\n%s", unformatted)
		code = 1
	}
	// go test with no package would test the current directory: skip an empty call.
	for _, call := range []struct{ flags, pkgs []string }{
		{[]string{"test", "-trimpath"}, cached},
		{[]string{"test", "-count=1", "-trimpath"}, apart},
	} {
		if len(call.pkgs) == 0 {
			continue
		}
		cmd := exec.Command("go", append(call.flags, call.pkgs...)...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = root, stdout, stderr
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit) && exit.ExitCode() > 0:
			code = exit.ExitCode()
		default:
			fmt.Fprintln(stderr, "changed: go test:", err)
			code = 1
		}
	}
	return code
}

// gofmtList returns what gofmt -l prints for the .go files that still exist under root.
func gofmtList(root string, files []string) (string, error) {
	args := []string{"-l", "--"}
	for _, f := range files {
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, f)); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		args = append(args, f)
	}
	if len(args) == 2 {
		return "", nil // gofmt with no file would read stdin
	}
	slices.Sort(args[2:])
	out, err := output(root, "gofmt", args...)
	return string(out), err
}

// output runs a command in dir ("" is the current one) and returns its stdout.
func output(dir, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	var stderr bytes.Buffer
	cmd.Dir, cmd.Stderr = dir, &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// changedFiles returns the repository's root and the paths, relative to it, that differ
// between the working tree and the point where HEAD left origin/main.
func changedFiles() (string, []string, error) {
	out, err := output("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, err
	}
	root := strings.TrimSuffix(string(out), "\n")
	if _, err := output(root, "git", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main"); err != nil {
		return "", nil, errors.New("no origin/main: run git fetch origin main")
	}
	out, err = output(root, "git", "merge-base", "refs/remotes/origin/main", "HEAD")
	if err != nil {
		return "", nil, err
	}
	var files []string
	for _, args := range [][]string{
		{"diff", "--name-only", "--no-renames", "-z", strings.TrimSpace(string(out)), "--"},
		{"ls-files", "--others", "--exclude-standard", "-z"},
	} {
		out, err := output(root, "git", args...)
		if err != nil {
			return "", nil, err
		}
		for _, f := range strings.Split(string(out), "\x00") {
			if f != "" {
				files = append(files, f)
			}
		}
	}
	return root, files, nil
}

// list returns the packages of the module at root.
func list(root string) ([]pkg, error) {
	out, err := output(root, "go", "list", "-e", "-json=ImportPath,Dir,Imports,TestImports,XTestImports,Module", "./...")
	if err != nil {
		return nil, err
	}
	var pkgs []pkg
	for d := json.NewDecoder(bytes.NewReader(out)); ; {
		var p pkg
		if err := d.Decode(&p); err == io.EOF {
			return pkgs, nil
		} else if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		dir, err := filepath.Rel(root, p.Dir)
		if err != nil {
			return nil, err
		}
		p.Dir = filepath.ToSlash(dir)
		pkgs = append(pkgs, p)
	}
}

// affected returns, sorted, the import paths of the packages the changed files belong to
// and of those that import them, and the files that belong to no package.
func affected(pkgs []pkg, files []string) (selected, unmatched []string) {
	byDir := map[string]string{}
	module := ""
	for _, p := range pkgs {
		byDir[p.Dir] = p.ImportPath
		module = p.Module.Path
	}
	hit := map[string]bool{}
	all := false
	for _, f := range files {
		dir := path.Dir(f)
		switch {
		case f == "go.mod" || f == "go.sum":
			all = true
		case strings.HasSuffix(f, ".go") && byDir[dir] == "" && !goIgnores(dir):
			// Go would list the directory if it still held the file: the package is gone.
			hit[path.Join(module, dir)] = true
		case strings.HasSuffix(f, ".go") && byDir[dir] != "":
			hit[byDir[dir]] = true
		default:
			// The walk stops short of the root, which every file is under.
			for dir != "." && byDir[dir] == "" {
				dir = path.Dir(dir)
			}
			if dir == "." {
				unmatched = append(unmatched, f)
			} else {
				hit[byDir[dir]] = true
			}
		}
	}

	imports := func(list []string) bool {
		return slices.ContainsFunc(list, func(i string) bool { return hit[i] })
	}
	for grew := true; grew; {
		grew = false
		for _, p := range pkgs {
			if !hit[p.ImportPath] && imports(p.Imports) {
				hit[p.ImportPath], grew = true, true
			}
		}
	}
	// A package's tests are importers too, but nothing imports a test: they do not go on.
	for _, p := range pkgs {
		if all || hit[p.ImportPath] || imports(p.TestImports) || imports(p.XTestImports) {
			selected = append(selected, p.ImportPath)
		}
	}
	slices.Sort(selected)
	slices.Sort(unmatched)
	return slices.Compact(selected), slices.Compact(unmatched)
}

// goIgnores says whether "./..." skips the directory.
func goIgnores(dir string) bool {
	return dir != "." && slices.ContainsFunc(strings.Split(dir, "/"), func(e string) bool {
		return e == "testdata" || e == "vendor" || strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_")
	})
}

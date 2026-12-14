package archtest_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// copySize is the size a blob has to pass for its copies to count.
const copySize = 200

// frozenDir holds the snapshots of released versions. Their files were written by a
// released binary and are never edited, so they must not follow the live file they
// once matched: they are not counted as copies.
const frozenDir = "testdata/compat/"

// copies returns one message for each content of more than copySize bytes that the
// index of the repository at dir holds at two or more paths outside frozenDir. The
// messages name every path, in the order of each group's first path.
func copies(dir string) ([]string, error) {
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
		}
		return string(out), nil
	}
	listing, err := git("ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	if listing == "" {
		return nil, fmt.Errorf("git ls-files lists nothing in %s", dir)
	}
	paths := map[string][]string{} // blob hash → the paths that hold it
	for _, entry := range strings.Split(strings.TrimSuffix(listing, "\x00"), "\x00") {
		info, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(info) // mode, hash, stage
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-files: unexpected entry %q", entry)
		}
		if fields[0] == "160000" { // a gitlink is a commit, not a file
			continue
		}
		if strings.HasPrefix(path, frozenDir) {
			continue
		}
		// A conflict lists a path once per stage.
		if hash := fields[1]; !slices.Contains(paths[hash], path) {
			paths[hash] = append(paths[hash], path)
		}
	}
	var out []string
	for hash, group := range paths {
		if len(group) < 2 {
			continue
		}
		s, err := git("cat-file", "-s", hash)
		if err != nil {
			return nil, err
		}
		size, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("git cat-file -s %s: %w", hash, err)
		}
		if size <= copySize {
			continue
		}
		slices.Sort(group)
		out = append(out, fmt.Sprintf("the same %d bytes are tracked at %s: keep one copy", size, strings.Join(group, ", ")))
	}
	// Every message is the size and then the paths, so order by the paths.
	slices.SortFunc(out, func(a, b string) int {
		_, a, _ = strings.Cut(a, " tracked at ")
		_, b, _ = strings.Cut(b, " tracked at ")
		return strings.Compare(a, b)
	})
	return out, nil
}

func TestNoTrackedFileIsACopy(t *testing.T) {
	found, err := copies(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range found {
		t.Error(m)
	}
}

func TestCopyCheckFindsCopies(t *testing.T) {
	long := strings.Repeat("a", copySize+1)
	other := strings.Repeat("b", copySize+1)
	cases := []struct {
		name      string
		tracked   map[string]string
		untracked map[string]string
		want      [][]string // the paths each message names
	}{
		{name: "two copies", tracked: map[string]string{"x": long, "d/y": long}, want: [][]string{{"d/y", "x"}}},
		{name: "copies at the limit", tracked: map[string]string{"x": long[1:], "y": long[1:]}},
		{name: "one byte apart", tracked: map[string]string{"x": long, "y": long[1:] + "b"}},
		{name: "three copies", tracked: map[string]string{"x": long, "y": long, "z": long}, want: [][]string{{"x", "y", "z"}}},
		{name: "two pairs", tracked: map[string]string{"a": long, "b": other, "c": long, "d": other},
			want: [][]string{{"a", "c"}, {"b", "d"}}},
		{name: "one untracked", tracked: map[string]string{"x": long}, untracked: map[string]string{"y": long}},
		{name: "a frozen copy", tracked: map[string]string{"x": long, "testdata/compat/v1/x": long}},
		{name: "copies beside a frozen one", tracked: map[string]string{"x": long, "y": long, "testdata/compat/v1/x": long},
			want: [][]string{{"x", "y"}}},
		{name: "copies in other testdata", tracked: map[string]string{"x": long, "testdata/x": long},
			want: [][]string{{"testdata/x", "x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			git := func(args ...string) {
				t.Helper()
				if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			write := func(path, data string) {
				t.Helper()
				full := filepath.Join(dir, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git("init", "-q")
			for path, data := range c.tracked {
				write(path, data)
				git("add", "--", path)
			}
			for path, data := range c.untracked {
				write(path, data)
			}
			found, err := copies(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != len(c.want) {
				t.Fatalf("got %d messages, want %d: %q", len(found), len(c.want), found)
			}
			for i, paths := range c.want {
				if !strings.Contains(found[i], " at "+strings.Join(paths, ", ")+":") {
					t.Errorf("message %d is %q, want the paths %v", i, found[i], paths)
				}
			}
		})
	}
}

func TestCopyCheckFailsOutsideARepository(t *testing.T) {
	dir := t.TempDir()
	// git looks in the parents too: stop it at the parent of dir.
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if found, err := copies(dir); err == nil {
		t.Fatalf("copies outside a repository: %q and no error", found)
	}
}

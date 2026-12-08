// The scans read text, line by line. They cannot see a program name held in a
// variable or built at run time, nor a call split over several lines.
//
// This file is scanned too, so every pattern and fixture that would match is built
// by concatenation.
package guard_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type rule struct {
	re  *regexp.Regexp
	use string // what to do instead; part of every report
}

const (
	pk = "pk" + "ill"
	ka = "kill" + "all"
	cl = "cla" + "ude"

	byPID      = "kill by pid only, a pid you started"
	ownServer  = "start your own throwaway server on a free port, or use a made-up address such as 127.0.0.1:1 where nothing connects"
	ownData    = "use a data dir under t.TempDir()"
	fakeClaude = "use the fake, kit/" + cl + "/testdata/bin/" + cl + ", by its path, or through a PATH that holds the fake first"

	quote   = "[\"`]"
	program = "(?:[^\"`]*/)?" + cl + quote // a Go literal naming the program
)

var killRules = []rule{
	// A match on the whole command line: -f, a bundle holding f, or --full.
	{regexp.MustCompile(`\b` + pk + `\b.*?[\s"',]-(?:-full\b|[A-Za-z0-9]*f[A-Za-z0-9]*)`), byPID},
	{regexp.MustCompile(`\b` + ka + `\b`), byPID},
}

var testRules = []rule{
	{regexp.MustCompile(`:493` + `74\b`), ownServer},
	{regexp.MustCompile(`\.ai-` + `memory|\.local/share/ai-` + `memory|["']\.local["'],\s*["']share["'],\s*["']ai-` + `memory["']`), ownData},
	// Go: the program of exec.Command or exec.CommandContext.
	{regexp.MustCompile(`\bexec\.Command(?:\(|Context\([^,]*,)\s*` + quote + program), fakeClaude},
	// Go: a shell script that starts with the program.
	{regexp.MustCompile(`(?:\bsh\(|"-e?c",)\s*` + quote + cl + ` `), fakeClaude},
	// Python: the first program or command of a process call, list or string.
	{regexp.MustCompile(`\b(?:subprocess\.\w+|os\.(?:system|popen|exec\w*|spawn\w*))\(\s*(?:os\.P_\w+,\s*)?\[?\s*` +
		`f?["'](?:[^"'\s]*/)?` + cl + `["'\s]`), fakeClaude},
}

// allowedKillMentions is every file that may mention killing by pattern, with the
// exact number of lines that do.
var allowedKillMentions = map[string]int{
	".berimbau/agents/builder.md": 1, // tells the builder not to
	".berimbau/agents/fixer.md":   1, // tells the fixer not to
	".berimbau/checks/review.md":  1, // tells the reviewer to refuse it
	".audit/v1-engine-core.tsv":   1, // history: the record of the mistake
}

type hit struct {
	line      int
	text, use string
}

// hits is one hit per matching line of src and rule.
func hits(src []byte, rules []rule) []hit {
	var out []hit
	for i, line := range strings.Split(string(src), "\n") {
		for _, r := range rules {
			if m := r.re.FindString(line); m != "" {
				out = append(out, hit{i + 1, m, r.use})
			}
		}
	}
	return out
}

func report(name string, h hit) string {
	return fmt.Sprintf("%s:%d: %s: %s", name, h.line, h.text, h.use)
}

func scan(name string, src []byte, rules []rule) []string {
	var out []string
	for _, h := range hits(src, rules) {
		out = append(out, report(name, h))
	}
	return out
}

// isTestFile says whether the test rules apply to name. testdata holds the fakes.
func isTestFile(name string) bool {
	if slices.Contains(strings.Split(path.Dir(name), "/"), "testdata") {
		return false
	}
	base := path.Base(name)
	return strings.HasSuffix(base, "_test.go") ||
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")
}

// check reads the names under root. kill holds what the kill rules found beyond
// allow, and each stale entry of allow; services holds what the test rules found.
func check(root string, names []string, allow map[string]int) (kill, services []string) {
	mentions := map[string]int{} // matching lines of each allowed file
	for _, name := range names {
		full := filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		}
		var src []byte
		if err == nil {
			src, err = os.ReadFile(full)
		}
		if err != nil {
			kill = append(kill, fmt.Sprintf("%s: not scanned: %v", name, err))
			continue
		}
		found := hits(src, killRules)
		lines := map[int]bool{}
		for _, h := range found {
			lines[h.line] = true
		}
		want, listed := allow[name]
		if listed {
			mentions[name] = len(lines)
		}
		if !listed || len(lines) > want {
			for _, h := range found {
				kill = append(kill, report(name, h))
			}
		}
		if isTestFile(name) {
			services = append(services, scan(name, src, testRules)...)
		}
	}
	for name, want := range allow {
		if got := mentions[name]; got != want {
			kill = append(kill, fmt.Sprintf("%s: allowedKillMentions says %d matching lines, the file has %d: "+
				"%s; a lower count means the entry is stale, so correct or remove it", name, want, got, byPID))
		}
	}
	return kill, services
}

// files is every file of the git work tree at root that is tracked, or new and not
// ignored.
func files(t *testing.T, root string) []string {
	t.Helper()
	// Go's test cache does not see what a subprocess reads. Reading the directories
	// here makes a newly added file invalidate a cached pass.
	err := fs.WalkDir(os.DirFS(root), ".", func(_ string, d fs.DirEntry, err error) error {
		switch {
		case errors.Is(err, fs.ErrNotExist): // removed while walking
			return nil
		case err != nil:
			return err
		case d.IsDir() && d.Name() == ".git":
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
		t.Fatalf("git ls-files in %s: %v", root, err)
	}
	names := strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 })
	if len(names) == 0 {
		t.Fatalf("git ls-files listed nothing in %s", root)
	}
	slices.Sort(names)
	return slices.Compact(names) // a conflicted file is listed once per stage
}

var repo = filepath.Join("..", "..")

func TestNoKillByPattern(t *testing.T) {
	kill, _ := check(repo, files(t, repo), allowedKillMentions)
	for _, r := range kill {
		t.Error(r)
	}
}

func TestTestsStayAwayFromRealServices(t *testing.T) {
	names := files(t, repo)
	for _, suffix := range []string{"_test.go", ".py"} {
		if !slices.ContainsFunc(names, func(n string) bool { return isTestFile(n) && strings.HasSuffix(n, suffix) }) {
			t.Fatalf("saw no test file ending in %s", suffix)
		}
	}
	_, services := check(repo, names, allowedKillMentions)
	for _, r := range services {
		t.Error(r)
	}
}

// oneReport requires exactly one report for line, naming the file, the line and use.
func oneReport(t *testing.T, rules []rule, line, use string) {
	t.Helper()
	got := scan("a/f", []byte("first\n"+line+"\n"), rules)
	if len(got) != 1 || !strings.HasPrefix(got[0], "a/f:2: ") || !strings.HasSuffix(got[0], ": "+use) {
		t.Errorf("scan(%q) = %q, want one report at a/f:2 ending in %q", line, got, use)
	}
}

func noReport(t *testing.T, rules []rule, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if got := scan("a/f", []byte(line), rules); len(got) != 0 {
			t.Errorf("scan(%q) = %q, want none", line, got)
		}
	}
}

func TestScanReportsKillByPattern(t *testing.T) {
	for _, line := range []string{
		pk + " -f x",
		pk + " -9 -f x",
		pk + " -9f x",
		pk + " --full x",
		`exec.Command("` + pk + `", "-f", "x")`,
		ka + " x",
	} {
		oneReport(t, killRules, line, "kill by pid only, a pid you started")
	}
}

func TestScanAllowsKillByPid(t *testing.T) {
	noReport(t, killRules, "kill 123", pk+" -P 123", "s"+ka, "")
}

func TestScanReportsRealAIMemory(t *testing.T) {
	for _, line := range []string{"http://127.0.0.1:493" + "74", "localhost:493" + "74"} {
		oneReport(t, testRules, line, ownServer)
	}
	for _, line := range []string{
		"~/.ai-" + "memory",
		".local/share/ai-" + "memory",
		`filepath.Join(home, ".local", "share", "ai-` + `memory")`,
		`os.path.join(home, '.local', 'share', 'ai-` + `memory')`,
	} {
		oneReport(t, testRules, line, ownData)
	}
	noReport(t, testRules, "127.0.0.1:0", ":493"+"740", `home + "/.local/share"`)
}

func TestScanReportsClaudeExec(t *testing.T) {
	for _, line := range []string{
		`exec.Command("` + cl + `", "-p")`,
		`exec.CommandContext(ctx, "` + cl + `")`,
		`exec.Command("/usr/local/bin/` + cl + `")`,
		`sh("` + cl + ` -p x")`,
		`exec.Command("sh", "-c", "` + cl + ` -p x")`,
		`subprocess.run(["` + cl + `", "-p"])`,
		`os.system("` + cl + ` -p")`,
		`os.execvp("` + cl + `", a)`,
		`os.spawnlp(os.P_WAIT, '` + cl + `', 'x')`,
	} {
		oneReport(t, testRules, line, fakeClaude)
	}
}

func TestScanAllowsFakesAndNames(t *testing.T) {
	noReport(t, testRules,
		`exec.LookPath("`+cl+`")`,
		`b.sh("command -v `+cl+`")`,
		`shutil.which("`+cl+`", path=P)`,
		`["`+cl+`"] + argv[1:]`,
		`filepath.Join(dir, "runners", "`+cl+`")`,
		`runner = "`+cl+`"`,
	)
}

func plant(t *testing.T, dir, name, text string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFindsPlantedFiles(t *testing.T) {
	dir := t.TempDir()
	planted := map[string]string{
		"a.sh":                   pk + " -f x\n",
		"x_test.go":              `exec.Command("` + cl + `")` + "\n",
		"test_x.py":              `os.system("` + cl + ` -p")` + "\n",
		"testdata/bin/test_y.py": `os.system("` + cl + ` -p")` + "\n",
		"main.go":                `const url = "http://127.0.0.1:493` + `74"` + "\n",
	}
	var names []string
	for name, text := range planted {
		plant(t, dir, name, text)
		names = append(names, name)
	}
	slices.Sort(names)
	kill, services := check(dir, names, nil)
	if len(kill) != 1 || !strings.HasPrefix(kill[0], "a.sh:1: ") {
		t.Errorf("kill = %q, want a.sh", kill)
	}
	if len(services) != 2 || !strings.HasPrefix(services[0], "test_x.py:1: ") || !strings.HasPrefix(services[1], "x_test.go:1: ") {
		t.Errorf("services = %q, want test_x.py and x_test.go", services)
	}
}

func TestCheckAllowanceIsExact(t *testing.T) {
	line := pk + " -f x, or " + ka + "\n" // two rules, one line
	for _, tc := range []struct {
		name, text string
		bad        bool
	}{
		{"exact", line, false},
		{"more", line + line, true},
		{"none left", "kill 1\n", true},
		{"missing", "", true},
	} {
		dir := t.TempDir()
		if tc.name != "missing" {
			plant(t, dir, "a.md", tc.text)
		}
		kill, _ := check(dir, []string{"a.md"}, map[string]int{"a.md": 1})
		if got := len(kill) > 0; got != tc.bad {
			t.Errorf("%s: kill = %q, want reports: %v", tc.name, kill, tc.bad)
		}
		if tc.bad && !strings.Contains(kill[len(kill)-1], "stale") {
			t.Errorf("%s: kill = %q, want the entry named", tc.name, kill)
		}
	}

	dir := t.TempDir()
	plant(t, dir, "real.sh", line)
	if err := os.Symlink("real.sh", filepath.Join(dir, "link.sh")); err != nil {
		t.Fatal(err)
	}
	plant(t, dir, "sub/keep", "")
	if kill, _ := check(dir, []string{"deleted.sh", "link.sh", "sub"}, nil); len(kill) != 0 {
		t.Errorf("kill = %q, want a deleted name, a symlink and a directory skipped", kill)
	}
}

func TestFilesListsNewUnignoredFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	plant(t, dir, ".gitignore", "ignored\n")
	plant(t, dir, "added", "")
	plant(t, dir, "new/untracked", "")
	plant(t, dir, "ignored", "")
	git("add", "added", ".gitignore")
	if got, want := files(t, dir), []string{".gitignore", "added", "new/untracked"}; !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

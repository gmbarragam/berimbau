package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// planFile writes a plan whose Changes section names n files and returns its path.
func planFile(t *testing.T, n int) string {
	t.Helper()
	var s strings.Builder
	s.WriteString("# t\n\n## Changes\n")
	for i := range n {
		fmt.Fprintf(&s, "- `internal/cli/f%d.go`\n", i)
	}
	return write(t, t.TempDir(), "task.md", s.String())
}

func write(t *testing.T, dir, name, data string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func check(args ...string) (int, string) {
	var out, errs bytes.Buffer
	code := run(args, &out, &errs)
	return code, out.String() + errs.String()
}

func TestPlanCheckRealPlans(t *testing.T) {
	for plan, want := range map[string]int{"01m9t70c": 1, "01m9t866": 1, "01m9tbr7": 0} {
		if code, out := check("-plan", filepath.Join("testdata", "plans", plan+".md")); code != want {
			t.Errorf("%s: exit %d, want %d\n%s", plan, code, want, out)
		}
	}
}

func TestPlanSizeNames(t *testing.T) {
	for name, c := range map[string]struct {
		changes string
		want    []string
	}{
		"backticked path":       {"- in `internal/cli/cli.go`", []string{"internal/cli/cli.go"}},
		"directory":             {"- in `internal/cli`", []string{"internal/cli"}},
		"heading word":          {"### internal/engine, internal/contract.", []string{"internal/contract", "internal/engine"}},
		"subheading span":       {"### The rule (`scripts/x/plan.go`, new)", []string{"scripts/x/plan.go"}},
		"bare file":             {"- `act.go`, `a.md`, `a.txt`, `a.toml`, `a.json`, `a.sh`", []string{"a.json", "a.md", "a.sh", "a.toml", "a.txt", "act.go"}},
		"heading span, spaces":  {"### run `go run ./scripts/x` here", nil},
		"identifier":            {"- `board.Resolved`, `Units()`, `a = b/c`, `x/*`, `$HOME/x`", nil},
		"not a file":            {"- `https://x.org/a.md`, `card/<id>`, `origin/HEAD`, `./...`", nil},
		"outside a span":        {"- edit internal/cli/cli.go", nil},
		"fenced block":          {"```sh\n## Docs\n`a.go`\n```\n- `b.go`\n   ~~~\n`c.go`\n   ~~~", []string{"b.go"}},
		"next section":          {"- `a.go`\n## Tests to add\n- `b.go`", []string{"a.go"}},
		"repeated":              {"- `a/b.go` and `a/b.go`", []string{"a/b.go"}},
		"bare and full path":    {"- `board.toml`, `.berimbau/board.toml`, `oard.toml`", []string{".berimbau/board.toml", "oard.toml"}},
		"line number":           {"- `x.go:12`, `x.go`, `y.go:3-9`", []string{"x.go", "y.go"}},
		"no changes to be seen": {"", nil},
	} {
		p := readPlan("## Goal\n`goal.go`\n## Changes\n" + c.changes + "\n")
		if !p.changes || !slices.Equal(p.files, c.want) {
			t.Errorf("%s: files %q (section %t), want %q", name, p.files, p.changes, c.want)
		}
	}
}

func TestPlanSizePackages(t *testing.T) {
	p := readPlan("## Changes\n`internal/cli/a.go` `internal/cli/b.go` `scripts/verify` `cmd/berimbau/main.go` `docs/a.md` `/.berimbau/x` `c.go`")
	want := []string{".berimbau", "cmd/berimbau", "docs", "internal/cli", "scripts/verify"}
	if !slices.Equal(p.packages, want) {
		t.Errorf("packages %q, want %q", p.packages, want)
	}
}

func TestPlanCheckLimits(t *testing.T) {
	if code, out := check("-plan", planFile(t, maxPlanFiles)); code != 0 {
		t.Errorf("at the limit: exit %d\n%s", code, out)
	}
	code, out := check("-plan", planFile(t, maxPlanFiles+1))
	if code != 1 {
		t.Errorf("over the limit: exit %d", code)
	}
	wantLines(t, out,
		fmt.Sprintf("it names %d files, over the limit of %d", maxPlanFiles+1, maxPlanFiles),
		"internal/cli/f0.go",
		fmt.Sprintf("each naming at most %d files. End with `BERIMBAU: needs_human: split:`", maxPlanFiles),
		"Do not drop scope or hide names to fit.")
}

func TestPlanCheckRefusesUnreadable(t *testing.T) {
	dir := t.TempDir()
	for _, file := range []string{
		write(t, dir, "empty.md", ""),
		write(t, dir, "other.md", "## Goal\n`a.go`\n```\n## Changes\n```\n"),
		filepath.Join(dir, "missing.md"),
	} {
		if code, out := check("-plan", file); code != 1 {
			t.Errorf("%s: exit %d, want 1\n%s", filepath.Base(file), code, out)
		}
	}
	for _, args := range [][]string{
		{"-plan", planFile(t, 1), "-runs", dir},
		{"-plan", planFile(t, 1), "-repo", dir},
		{},
	} {
		if code, out := check(args...); code != 2 {
			t.Errorf("%q: exit %d, want 2\n%s", args, code, out)
		}
	}
}

// boardRun writes a finished run of card: its step, its limit in minutes and whether it
// timed out, then the files given as name and content pairs.
func boardRun(t *testing.T, dir, card, id, step string, minutes int, timedOut bool, files ...string) {
	t.Helper()
	d := filepath.Join(dir, card, id)
	write(t, d, "exit.json", fmt.Sprintf(`{"timed_out":%t,"duration_ms":1000,"ended_at":"2026-12-14T03:00:00-03:00"}`, timedOut))
	write(t, d, "spec.json", fmt.Sprintf(`{"env":["BERIMBAU_STEP=%s"],"timeout_ns":%d}`, step, int64(minutes)*60e9))
	for i := 0; i+1 < len(files); i += 2 {
		write(t, d, files[i], files[i+1])
	}
}

const (
	cardB = "eeeeeeeeeeeeeeeeeeeeeeeeee"
	cardC = "ffffffffffffffffffffffffff"
	runD  = "gggggggggggggggggggggggggg"
	usage = `{"usage":{"tokens_in":9999},"models":[{"tokens_in":1,"tokens_out":20,"cache_read":300,"cache_write":4000},{"tokens_in":50000}]}`
)

// row is the PLAN SIZE line of card, its columns one space apart.
func row(t *testing.T, got, card string) string {
	t.Helper()
	_, section, ok := strings.Cut(got, "\nPLAN SIZE")
	if !ok {
		t.Fatalf("no PLAN SIZE section:\n%s", got)
	}
	for _, l := range strings.Split(section, "\n") {
		if strings.HasPrefix(l, card+" ") {
			return strings.Join(strings.Fields(l), " ")
		}
	}
	return ""
}

func TestReportPlanSize(t *testing.T) {
	dir := t.TempDir()
	// cardA: replanned before its first build, and again after it; the build timed out
	// and then passed.
	boardRun(t, dir, cardA, runA, "plan", 20, false, "task.md", "## Changes\n`a.go` `b.go` `c.go`")
	boardRun(t, dir, cardA, runB, "plan", 20, false, "task.md", "## Changes\n`a.go` `internal/x/b.go`")
	boardRun(t, dir, cardA, runC, "build", 15, true, "meta.json", usage)
	boardRun(t, dir, cardA, runD, "build", 30, false, "meta.json", `{"usage":{"tokens_in":5}}`)
	boardRun(t, dir, cardA, "h"+runD[1:], "plan", 20, false, "task.md", "## Changes\n`z.go`")
	// cardB: a plan over the limit, and a build that left no usage.
	big, err := os.ReadFile(planFile(t, maxPlanFiles+1))
	if err != nil {
		t.Fatal(err)
	}
	boardRun(t, dir, cardB, runA, "plan", 20, false, "task.md", string(big))
	boardRun(t, dir, cardB, runB, "build", 30, false)
	// cardC: no plan.
	boardRun(t, dir, cardC, runA, "build", 20, true)

	got := report(t, dir)
	for card, want := range map[string]string{
		cardA: cardA + " 2 1 2 1 (15m,30m) under 20m: weaker 54326 - -",
		cardB: fmt.Sprintf("%s %d 1 1 0 (30m) - - -", cardB, maxPlanFiles+1),
		cardC: "",
	} {
		if r := row(t, got, card); r != want {
			t.Errorf("row %q, want %q", r, want)
		}
	}
	if strings.Index(got, cardA+" ") > strings.Index(got, cardB+" ") {
		t.Errorf("rows are not sorted by files:\n%s", got)
	}
	wantLines(t, got,
		fmt.Sprintf("limit %d files. Built cards with a build timeout: 1 of 1 at or under it, 0 of 1 over it", maxPlanFiles),
		fmt.Sprintf("smallest plan with a timeout: 2 files; largest plan without one: %d files", maxPlanFiles+1),
		cardB+"/"+runB+": no readable usage in meta.json")

	wantLines(t, report(t, t.TempDir()), "PLAN SIZE", "0 of 0 at or under it, 0 of 0 over it", "smallest plan with a timeout: none files")
}

func TestReportLinesAdded(t *testing.T) {
	repo, dir := t.TempDir(), t.TempDir()
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "t")
		t.Setenv("GIT_"+k+"_EMAIL", "t@example.com")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	g := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
	}
	commit := func(name, data string) {
		write(t, repo, name, data)
		g("add", "-A")
		g("commit", "-qm", name)
	}
	g("init", "-qb", "main")
	commit("base", "base\n")
	g("switch", "-qc", "topic")
	commit("text", "1\n2\n3\n")
	commit("binary", "a\x00b\n")
	g("switch", "-q", "main")
	commit("other", "not the card's\n") // on main after the branch: not the card's lines
	g("merge", "-q", "--no-ff", "-m", "Merge pull request #7 from o/card/"+cardA, "topic")
	for _, card := range []string{cardA, cardB} {
		boardRun(t, dir, card, runA, "plan", 20, false, "task.md", "## Changes\n`a.go`")
	}

	code, got := check("-runs", dir, "-repo", repo)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, got)
	}
	for card, want := range map[string]string{cardA: " #7 3", cardB: " - -"} {
		if r := row(t, got, card); !strings.HasSuffix(r, want) {
			t.Errorf("row %q, want it to end %q", r, want)
		}
	}
}

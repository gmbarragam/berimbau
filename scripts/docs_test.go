package scripts

import (
	"bytes"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"berimbau/internal/cli"
)

// usageLine matches a command line of the overview of `berimbau help`.
var usageLine = regexp.MustCompile(`(?m)^  berimbau (\S+)`)

// listedCommands is the set of command names in the overview of `berimbau help`.
func listedCommands(t *testing.T) map[string]bool {
	t.Helper()
	var out, errb bytes.Buffer
	if code := cli.Main([]string{"help"}, strings.NewReader(""), &out, &errb, nil); code != 0 {
		t.Fatalf("berimbau help exited %d: %s", code, errb.String())
	}
	set, dups := commandsFromHelp(out.String())
	if len(dups) > 0 {
		t.Errorf("help lists %v twice", dups)
	}
	return set
}

// commandsFromHelp collects the second word of each usage line, and the names listed twice.
func commandsFromHelp(help string) (map[string]bool, []string) {
	set := map[string]bool{}
	var dups []string
	for _, m := range usageLine.FindAllStringSubmatch(help, -1) {
		if set[m[1]] {
			dups = append(dups, m[1])
		}
		set[m[1]] = true
	}
	return set, dups
}

// commandWord matches "berimbau <word>" where berimbau is not part of a path, a dotted name,
// a hyphenated name or an identifier (~/.config/berimbau, .berimbau, gmbarragam/berimbau,
// berimbau_linux_amd64 never match: they have no space and a lowercase word after).
var commandWord = regexp.MustCompile(`(^|[^\w./-])berimbau ([a-z][a-z-]*)`)

// proseWords are words that follow "berimbau" in prose and are not commands. Empty on
// purpose: reword the prose instead.
var proseWords = map[string]bool{}

type wordAt struct {
	word string
	line int
}

// commandWords lists every command word of text with its line, fenced blocks included.
func commandWords(text string) []wordAt {
	var out []wordAt
	for i, line := range strings.Split(text, "\n") {
		for _, m := range commandWord.FindAllStringSubmatch(line, -1) {
			if !proseWords[m[2]] {
				out = append(out, wordAt{m[2], i + 1})
			}
		}
	}
	return out
}

// unknownCommands reports each command word of text that is not in listed, with file and line.
func unknownCommands(file, text string, listed map[string]bool) []string {
	var bad []string
	for _, w := range commandWords(text) {
		if !listed[w.word] {
			bad = append(bad, fmt.Sprintf("%s:%d: berimbau %s is not a command of berimbau help", file, w.line, w.word))
		}
	}
	return bad
}

func TestDocsNameOnlyListedCommands(t *testing.T) {
	listed := listedCommands(t)
	for _, f := range []string{"README.md", "CONTRIBUTING.md"} {
		t.Run(f, func(t *testing.T) {
			text := readFile(t, "../"+f)
			if len(commandWords(text)) == 0 {
				t.Fatalf("%s names no command: the check would be vacuous", f)
			}
			for _, e := range unknownCommands(f, text, listed) {
				t.Error(e)
			}
		})
	}
}

func TestCommandWordsFindsCommands(t *testing.T) {
	text := "run `berimbau report <card>` then\n```\nberimbau tick --watch\n```"
	got := commandWords(text)
	want := []wordAt{{"report", 1}, {"tick", 3}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	for _, s := range []string{"`~/.config/berimbau`", ".berimbau/", "gmbarragam/berimbau", "berimbau_linux_amd64", "berimbau.toml"} {
		if got := commandWords(s); len(got) != 0 {
			t.Errorf("%q: got %v, want none", s, got)
		}
	}
}

func TestCommandWordsFlagsUnknown(t *testing.T) {
	text := "ok\nberimbau reprot\n"
	got := commandWords(text)
	if len(got) != 1 || got[0].word != "reprot" {
		t.Fatalf("got %v, want reprot", got)
	}
	bad := unknownCommands("X.md", text, map[string]bool{"report": true})
	if len(bad) != 1 || !strings.Contains(bad[0], "X.md:2") || !strings.Contains(bad[0], "reprot") {
		t.Errorf("got %v, want one error naming X.md:2 and reprot", bad)
	}
	if bad := unknownCommands("X.md", "berimbau report", map[string]bool{"report": true}); len(bad) != 0 {
		t.Errorf("listed command flagged: %v", bad)
	}
}

func TestCommandWordsEmpty(t *testing.T) {
	for _, s := range []string{"", "use berimbau\nnext", "berimbau"} {
		if got := commandWords(s); len(got) != 0 {
			t.Errorf("%q: got %v, want none", s, got)
		}
	}
}

func TestListedCommandsFromHelp(t *testing.T) {
	set := listedCommands(t)
	for _, w := range []string{"init", "tick", "report", "serve", "service", "upgrade", "flow", "graph", "inbox"} {
		if !set[w] {
			t.Errorf("listed commands lack %q", w)
		}
	}
	for _, w := range []string{"start", "agents", "config", "cards", "help-topic"} {
		if set[w] {
			t.Errorf("listed commands hold topic-only %q", w)
		}
	}
	_, dups := commandsFromHelp("  berimbau a\n  berimbau a\n")
	if len(dups) != 1 {
		t.Errorf("duplicates not detected: %v", dups)
	}
}

var scenariosLiteral = regexp.MustCompile(`(?s)SCENARIOS = \{(.*?)\}`)
var scenarioKey = regexp.MustCompile(`"([a-z-]+)":`)

// scenarioNamesIn returns the keys of the SCENARIOS literal in text.
func scenarioNamesIn(text string) map[string]bool {
	set := map[string]bool{}
	m := scenariosLiteral.FindStringSubmatch(text)
	if m == nil {
		return set
	}
	for _, k := range scenarioKey.FindAllStringSubmatch(m[1], -1) {
		set[k[1]] = true
	}
	return set
}

var scenarioBullet = regexp.MustCompile("(?m)^- `([a-z-]+)`")

// scenarioBullets returns the names of the "- `name`" bullets of text, and the duplicated ones.
func scenarioBullets(text string) (map[string]bool, []string) {
	set := map[string]bool{}
	var dups []string
	for _, m := range scenarioBullet.FindAllStringSubmatch(text, -1) {
		if set[m[1]] {
			dups = append(dups, m[1])
		}
		set[m[1]] = true
	}
	return set, dups
}

// scenarioDiff names the scenarios want has and got lacks, and those got has beyond want.
func scenarioDiff(want, got map[string]bool) (missing, extra []string) {
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return
}

// verifySection is the part of CONTRIBUTING.md about scripts/verify: its scenario list.
func verifySection(text string) string {
	_, rest, ok := strings.Cut(text, "## Showing a change with the real binary")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, "\n## "); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func TestContributingListsEveryVerifyScenario(t *testing.T) {
	want := scenarioNamesIn(readFile(t, "verify"))
	if len(want) == 0 {
		t.Fatal("found no scenarios in scripts/verify")
	}
	got, dups := scenarioBullets(verifySection(readFile(t, "../CONTRIBUTING.md")))
	if len(dups) > 0 {
		t.Errorf("CONTRIBUTING.md lists %v twice", dups)
	}
	missing, extra := scenarioDiff(want, got)
	if len(missing) > 0 || len(extra) > 0 {
		t.Errorf("CONTRIBUTING.md scenarios differ from scripts/verify: missing %v, extra %v", missing, extra)
	}
}

func TestVerifyScenarioNames(t *testing.T) {
	got := scenarioNamesIn(`SCENARIOS = {"a": a, "b-c": b_c}`)
	if !reflect.DeepEqual(got, map[string]bool{"a": true, "b-c": true}) {
		t.Errorf("got %v", got)
	}
	if got := scenarioNamesIn("nothing here"); len(got) != 0 {
		t.Errorf("got %v, want none", got)
	}
	if n := len(scenarioNamesIn(readFile(t, "verify"))); n == 0 {
		t.Error("the real scripts/verify gives no scenario names")
	}
}

func TestScenarioBulletsParse(t *testing.T) {
	got, dups := scenarioBullets("- `local`: x\n- `lock-during-check`: y\n")
	if !reflect.DeepEqual(got, map[string]bool{"local": true, "lock-during-check": true}) || len(dups) != 0 {
		t.Errorf("got %v, dups %v", got, dups)
	}
	if got, _ := scenarioBullets("just prose with `local` in it"); len(got) != 0 {
		t.Errorf("prose gave %v", got)
	}
	if _, dups := scenarioBullets("- `local`: x\n- `local`: y\n"); !reflect.DeepEqual(dups, []string{"local"}) {
		t.Errorf("dups %v, want [local]", dups)
	}
}

func TestScenarioSetDiff(t *testing.T) {
	ab := map[string]bool{"a": true, "b": true}
	a := map[string]bool{"a": true}
	if m, e := scenarioDiff(ab, a); !reflect.DeepEqual(m, []string{"b"}) || len(e) != 0 {
		t.Errorf("missing %v extra %v", m, e)
	}
	if m, e := scenarioDiff(a, ab); len(m) != 0 || !reflect.DeepEqual(e, []string{"b"}) {
		t.Errorf("missing %v extra %v", m, e)
	}
	if m, e := scenarioDiff(ab, ab); len(m) != 0 || len(e) != 0 {
		t.Errorf("missing %v extra %v", m, e)
	}
}

package cli

import (
	"bytes"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// searchJSON runs `berimbau help search <args> --json` and decodes it.
func searchJSON(t *testing.T, args ...string) []helpMatch {
	t.Helper()
	code, out, errs := run(append([]string{"help", "search", "--json"}, args...)...)
	if code != exitOK || errs != "" {
		t.Fatalf("help search %q: exit %d, stderr %q", args, code, errs)
	}
	var matches []helpMatch
	if err := json.Unmarshal([]byte(out), &matches); err != nil {
		t.Fatalf("help search %q: %v in %q", args, err, out)
	}
	return matches
}

func pageNames(matches []helpMatch) (names []string) {
	for _, m := range matches {
		names = append(names, m.Page)
	}
	return names
}

func TestHelpSearchFindsTheOnlyPage(t *testing.T) {
	const word = "graphviz"
	var holding []string
	for _, p := range helpPages() {
		if strings.Contains(strings.ToLower(p.text), word) {
			holding = append(holding, p.open)
		}
	}
	if !slices.Equal(holding, []string{"berimbau help graph"}) {
		t.Fatalf("%q is in %q, want the graph command's page only: pick another word", word, holding)
	}
	code, out, errs := run("help", "search", word)
	if code != exitOK || errs != "" || !strings.HasPrefix(out, "graph  berimbau help graph\n    ") || strings.Contains(out, "\n\n") {
		t.Errorf("help search %s: exit %d, stderr %q, stdout %q", word, code, errs, out)
	}
}

func TestHelpSearchRanksBothWordsFirst(t *testing.T) {
	pages := []helpPage{
		{"many", "m", "apple\napple\napple\napple"},
		{"both", "b", "apple\npear"},
	}
	if got := pageNames(searchPages(pages, []string{"apple", "pear"})); !slices.Equal(got, []string{"both", "many"}) {
		t.Errorf("order %q, want both first", got)
	}
	got := searchJSON(t, "mermaid", "graphviz")
	if len(got) < 2 || !slices.Equal(got[0].Words, []string{"mermaid", "graphviz"}) || len(got[1].Words) != 1 {
		t.Errorf("want the page with both words first, then pages with one: %+v", got)
	}
}

func TestHelpSearchTiesAndOrder(t *testing.T) {
	pages := []helpPage{
		{"one", "", "x"},
		{"two", "", "x\nx"},
		{"also-two", "", "x\nx"},
		{"five", "", "x\nx\nx\nx\nx"},
		{"four", "", "x\nx\nx\nx"},
		{"none", "", "y"},
	}
	// five and four show three lines each: all their matching lines count.
	want := []string{"five", "four", "two", "also-two", "one"}
	if got := pageNames(searchPages(pages, []string{"x"})); !slices.Equal(got, want) {
		t.Errorf("order %q, want %q", got, want)
	}
}

func TestHelpSearchIgnoresCaseAndTakesSubstrings(t *testing.T) {
	found := searchJSON(t, "REAS")
	if !slices.ContainsFunc(found, func(m helpMatch) bool {
		return slices.ContainsFunc(m.Lines, func(l string) bool { return strings.Contains(l, "reason") })
	}) {
		t.Errorf("REAS found no line with reason: %+v", found)
	}
	pages := []helpPage{{"literal", "", "a [table] and x.*y"}, {"other", "", "a table and xy"}}
	for _, word := range []string{"[", ".*"} {
		if got := pageNames(searchPages(pages, []string{word})); !slices.Equal(got, []string{"literal"}) {
			t.Errorf("%q found %q, want the page that holds it as written", word, got)
		}
	}
}

func TestHelpSearchDuplicateWords(t *testing.T) {
	if got := queryWords([]string{"a", "A", "a"}); !slices.Equal(got, []string{"a"}) {
		t.Errorf("words %q, want [a]", got)
	}
	_, once, _ := run("help", "search", "gate")
	if _, thrice, _ := run("help", "search", "gate", "GATE", "gate"); thrice != once {
		t.Error("a repeated word changes the result")
	}
	_, two, _ := run("help", "search", "gate", "reason")
	if _, quoted, _ := run("help", "search", "gate reason"); quoted != two {
		t.Error("one quoted argument differs from two arguments")
	}
}

func TestHelpSearchShowsAtMostThreeLines(t *testing.T) {
	pages := []helpPage{{"p", "", "  apple 1\nnothing\napple 2\napple 3\napple 4\n\tapple and pear  "}}
	got := searchPages(pages, []string{"apple", "pear"})
	want := []string{"apple 1", "apple 2", "apple and pear"}
	if len(got) != 1 || !slices.Equal(got[0].Lines, want) {
		t.Errorf("lines %+v, want %q", got, want)
	}
}

func TestHelpSearchNoMatch(t *testing.T) {
	code, out, errs := run("help", "search", "zzqxv")
	if code != exitOK || errs != "" || !strings.HasPrefix(out, "no help page has these words\n") {
		t.Errorf("exit %d, stderr %q, stdout %q", code, errs, out)
	}
	for _, topic := range topics {
		if !strings.Contains(out, "\n  "+topic+"\n") {
			t.Errorf("no match does not list topic %s: %q", topic, out)
		}
	}
	if code, out, errs := run("help", "search", "zzqxv", "--json"); code != exitOK || out != "[]\n" || errs != "" {
		t.Errorf("--json: exit %d, stderr %q, stdout %q, want []", code, errs, out)
	}
}

func TestHelpSearchNoWords(t *testing.T) {
	for _, args := range [][]string{{}, {"--json"}, {""}, {"  "}, {"--"}} {
		code, out, errs := run(append([]string{"help", "search"}, args...)...)
		if code != exitInvalid || out != "" || errs != searchUsage+"\n" {
			t.Errorf("help search %q: exit %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
}

func TestHelpSearchJSONShape(t *testing.T) {
	_, after, _ := run("help", "search", "gate", "reason", "--json")
	_, before, _ := run("help", "search", "--json", "gate", "reason")
	if before != after {
		t.Error("--json before the words differs from --json after them")
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(after), &got); err != nil || len(got) == 0 {
		t.Fatalf("not an array of objects: %v: %q", err, after)
	}
	for _, m := range got {
		if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"command", "lines", "page", "words"}) {
			t.Errorf("keys %q", keys)
		}
	}
	// An escape byte would be written \u001b.
	if strings.Contains(after, "\x1b") || strings.Contains(after, `\u001b`) {
		t.Error("--json holds an escape code")
	}
}

func TestHelpSearchDashWords(t *testing.T) {
	got := searchJSON(t, "--test")
	if len(got) == 0 || !slices.Equal(got[0].Words, []string{"--test"}) {
		t.Errorf("--test is not searched for: %+v", got)
	}
	// After "--", --json is a word and the output is text.
	code, out, errs := run("help", "search", "--", "--json")
	if code != exitOK || errs != "" || strings.HasPrefix(out, "[") || !strings.Contains(out, "--json") {
		t.Errorf("-- --json: exit %d, stderr %q, stdout %q", code, errs, out)
	}
	if code, out, errs := run("help", "search", "--help"); code != exitOK || errs != "" || out != helpText("cmd-help") {
		t.Errorf("search --help: exit %d, stderr %q, want the help page", code, errs)
	}
}

func TestHelpSearchFlowHasTwoPages(t *testing.T) {
	var opens []string
	for _, m := range searchJSON(t, "flow") {
		if m.Page == "flow" {
			opens = append(opens, m.Command)
		}
	}
	slices.Sort(opens)
	if want := []string{"berimbau flow --help", "berimbau help flow"}; !slices.Equal(opens, want) {
		t.Errorf("flow pages open with %q, want %q", opens, want)
	}
}

func TestHelpSearchHighlights(t *testing.T) {
	const on, off = "\x1b[1m", "\x1b[0m"
	matches := []helpMatch{{Page: "p", Command: "c", Words: []string{"reas", "eason"},
		Lines: []string{"Reason and REASons", "none here", "easonreas"}}}
	var bold, plain bytes.Buffer
	writeMatches(&bold, matches, true)
	writeMatches(&plain, matches, false)
	want := "p  c\n    " + on + "Reason" + off + " and " + on + "REASon" + off + "s\n    none here\n    " +
		on + "easonreas" + off + "\n"
	if bold.String() != want {
		t.Errorf("highlighted %q, want %q", bold.String(), want)
	}
	if want := "p  c\n    Reason and REASons\n    none here\n    easonreas\n"; plain.String() != want {
		t.Errorf("plain %q, want %q", plain.String(), want)
	}
	if _, out, _ := run("help", "search", "gate"); strings.Contains(out, "\x1b") {
		t.Error("output that is no terminal holds an escape code")
	}
}

func TestEveryListedPageIsSearchable(t *testing.T) {
	_, overview, _ := run("help")
	_, after, ok := strings.Cut(overview, "topics (")
	if !ok {
		t.Fatal("the overview has no topic list")
	}
	after, _, _ = strings.Cut(after, "\n\n")
	var want []helpPage
	for _, m := range regexp.MustCompile(`(?m)^  (\w+)\s+\S`).FindAllStringSubmatch(after, -1) {
		want = append(want, helpPage{m[1], "berimbau help " + m[1], helpFor(m[1])})
	}
	listedTopics := len(want)
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  berimbau (\w+)`).FindAllStringSubmatch(overview, -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		open := "berimbau help " + name
		if slices.Contains(topics, name) {
			open = "berimbau " + name + " --help"
		}
		want = append(want, helpPage{name, open, helpText("cmd-" + name)})
	}
	if listedTopics != len(topics) || len(seen) != len(commandNames()) {
		t.Fatalf("read %d topics and %d commands from the overview", listedTopics, len(seen))
	}
	pages := helpPages()
	if len(pages) != len(want) {
		t.Errorf("%d pages, the overview lists %d", len(pages), len(want))
	}
	for _, w := range want {
		if !slices.Contains(pages, w) {
			t.Errorf("no page %s (%s) with its text", w.name, w.open)
			continue
		}
		longest := slices.MaxFunc(strings.Split(w.text, "\n"), func(a, b string) int { return len(a) - len(b) })
		if !slices.ContainsFunc(searchJSON(t, "--", longest), func(m helpMatch) bool { return m.Command == w.open }) {
			t.Errorf("searching %q does not find %s", longest, w.open)
		}
	}
}

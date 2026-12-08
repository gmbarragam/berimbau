package cli

import (
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"berimbau/internal/board"
	"berimbau/internal/config"
)

const vocabularyDoc = "../../docs/vocabulary.md"

// userName is one name a person types or reads, and where the code holds it.
type userName struct{ name, source string }

// userNames collects every user-facing name from the tables the program runs on.
// Nothing here lists a name by hand.
func userNames(t *testing.T) []userName {
	t.Helper()
	var names []userName
	add := func(source string, all ...string) {
		for _, name := range all {
			names = append(names, userName{name, source})
		}
	}
	for name := range commands {
		add("command", name)
	}
	for name := range ownCommands {
		add("command", name)
	}

	fs := flag.NewFlagSet("vocabulary", flag.ContinueOnError)
	var a call
	for _, def := range flagDefs {
		def(fs, &a)
	}
	fs.VisitAll(func(f *flag.Flag) {
		dashes := "--"
		if len(f.Name) == 1 {
			dashes = "-"
		}
		add("flag", dashes+f.Name)
	})

	add("value of --platform", platforms...)
	add("value of --runner", runners...)
	for name := range graphFormats {
		add("value of --format", name)
	}

	top, err := initFiles.ReadDir("initfiles")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range top {
		add("entry of initfiles/", e.Name())
		if !e.IsDir() {
			continue
		}
		inside, err := initFiles.ReadDir("initfiles/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range inside {
			add("entry of initfiles/"+e.Name()+"/", in.Name())
		}
	}

	tomlKeys(reflect.TypeOf(board.Board{}), map[reflect.Type]bool{}, func(k string) { add("board.toml key", k) })
	tomlKeys(reflect.TypeOf(config.Schema()), map[reflect.Type]bool{}, func(k string) { add("config.toml key", k) })

	slices.SortFunc(names, func(a, b userName) int {
		return strings.Compare(a.name+"\x00"+a.source, b.name+"\x00"+b.source)
	})
	return slices.Compact(names)
}

// tomlKeys reports the keys a TOML file decoded into typ may hold. Map keys are the
// user's own, so only what a map holds is walked.
func tomlKeys(typ reflect.Type, seen map[reflect.Type]bool, key func(string)) {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		tomlKeys(typ.Elem(), seen, key)
	case reflect.Struct:
		if seen[typ] {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			f := typ.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
			switch {
			case tag == "-":
			case f.Anonymous && tag == "":
				tomlKeys(f.Type, seen, key)
			case f.IsExported():
				if tag == "" {
					tag = f.Name
				}
				key(tag)
				tomlKeys(f.Type, seen, key)
			}
		}
	}
}

// vocabularyRows are the rows of the term | kind | meaning table in doc, each cell
// without its backticks.
func vocabularyRows(doc string) (rows [][]string) {
	inTable := false
	for _, line := range strings.Split(doc, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		// A cell writes a literal pipe as \|.
		cells := strings.Split(strings.ReplaceAll(strings.Trim(line, "|"), `\|`, "\x00"), "|")
		for i, c := range cells {
			cells[i] = strings.ReplaceAll(strings.Trim(strings.TrimSpace(c), "`"), "\x00", "|")
		}
		switch {
		case slices.Equal(cells, []string{"term", "kind", "meaning"}):
			inTable = true
		case inTable && strings.Trim(strings.Join(cells, ""), "-: ") != "":
			rows = append(rows, cells)
		}
	}
	return rows
}

// missingNames are the names that are no row's term.
func missingNames(doc string, names []userName) (missing []userName) {
	terms := map[string]bool{}
	for _, row := range vocabularyRows(doc) {
		terms[row[0]] = true
	}
	for _, n := range names {
		if !terms[n.name] {
			missing = append(missing, n)
		}
	}
	return missing
}

func readVocabulary(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(vocabularyDoc)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestVocabularyListsEveryName(t *testing.T) {
	for _, n := range missingNames(readVocabulary(t), userNames(t)) {
		t.Errorf("%q (%s) is not a term: add it to docs/vocabulary.md in English", n.name, n.source)
	}
}

func TestVocabularyCollectsEverySource(t *testing.T) {
	got := map[string]bool{}
	for _, n := range userNames(t) {
		got[n.name] = true
	}
	for _, want := range []string{
		"init", "status",
		"--platform", "--json", "-i",
		"local", "github", "claude", "none", "mermaid",
		"claude-runner", "board.toml", "shared", "all",
		"min_engine", "max_attempts", "isolated_home", "check",
		"auto_take", "key_file", "argv",
	} {
		if !got[want] {
			t.Errorf("the collector lost %q", want)
		}
	}
	for _, not := range []string{"-", "__run"} {
		if got[not] {
			t.Errorf("the collector has %q", not)
		}
	}
}

func TestVocabularyReportsMissing(t *testing.T) {
	const doc = "| term | kind | meaning |\n|---|---|---|\n| `init` | command | writes the `tick` board |\n"
	names := []userName{{"init", "command"}, {"tick", "command"}, {"--json", "flag"}}
	if got, want := missingNames(doc, names), names[1:]; !slices.Equal(got, want) {
		t.Errorf("missing %v, want %v", got, want)
	}
	if got := missingNames("", names); !slices.Equal(got, names) {
		t.Errorf("an empty document: missing %v, want every name", got)
	}
}

func TestVocabularyTermsAreUnique(t *testing.T) {
	rows := vocabularyRows(readVocabulary(t))
	if len(rows) == 0 {
		t.Fatal("docs/vocabulary.md has no term | kind | meaning table")
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row) != 3 || row[0] == "" || row[1] == "" || row[2] == "" {
			t.Errorf("row %q needs a term, a kind and a meaning", row)
			continue
		}
		if seen[row[0]] {
			t.Errorf("%q has two rows", row[0])
		}
		seen[row[0]] = true
		if strings.ContainsFunc(row[0], func(r rune) bool { return r > unicode.MaxASCII }) {
			t.Errorf("term %q is not ASCII", row[0])
		}
	}
}

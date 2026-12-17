package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// compatRoot holds one folder per release, testdata/compat/v<X.Y.Z>. The release pull request
// writes the folder of the version it publishes (scripts/freeze-release); from the version's tag
// on, the folder is never edited.
const compatRoot = "../../testdata/compat"

// compatDirs is the name of every directory under compatRoot.
func compatDirs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(compatRoot)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		t.Fatalf("%s holds no folder: the compat tests would run nothing", compatRoot)
	}
	return names
}

// valueFlags are the flags that take a value, with one each accepts.
var valueFlags = map[string]string{
	"--runner": "x", "--platform": "x", "--test": "x", "--evidence": "x", "--evidence-paths": "x",
	"--to": "x", "--repo": "x", "--repo-test": "x", "--card": "x", "--format": "x", "--from": "x", "--interval": "1h", "--since": "1h", "--depth": "1",
	"--key": "x", "--answered-by": "x",
}

// missingSurface is the lines the command line no longer takes and table does not list
// as removed.
func missingSurface(lines []string, table []deprecation) (missing []string) {
	for _, line := range lines {
		words := strings.Fields(line)
		removed := slices.ContainsFunc(table, func(d deprecation) bool {
			return d.removedIn != "" && (line == d.name || words[0] == d.name ||
				len(words) > 1 && words[0]+" "+words[1] == d.name)
		})
		if !removed && !takes(words, table) {
			missing = append(missing, line)
		}
	}
	return missing
}

// takes reports whether a line of the surface, after table's renames, still parses.
func takes(words []string, table []deprecation) bool {
	words, _, err := redirect(table, words)
	if err != nil {
		return false
	}
	name, rest := words[0], words[1:]
	sub, flag := "", ""
	for _, w := range rest {
		if strings.HasPrefix(w, "-") {
			flag = w
		} else {
			sub = w
		}
	}
	if name == "help" { // its arguments are read in search.go: run it
		args := []string{"help"}
		if sub != "" {
			args = append(args, sub, "card")
		}
		if flag != "" {
			args = append(args, flag)
		}
		var out, errOut bytes.Buffer
		return (flag == "" || helpTakes(sub, flag)) &&
			Main(args, strings.NewReader(""), &out, &errOut, nil) == exitOK
	}
	spec, ok := commands[name]
	if !ok {
		if _, own := ownCommands[name]; !own {
			return false
		}
		spec = ownSpecs[name]
	}
	var args []string
	if sub != "" {
		_, isBoards := boardsActions[sub]
		switch {
		case name == "boards" && sub == "scan":
			spec = scanSpec // its own parser, after the word
		case name == "service" && serviceActions[sub] != nil:
			args = []string{sub}
		case name == "boards" && isBoards:
			args = []string{sub, "x"}
		default:
			return false
		}
	}
	for len(args) < spec.min {
		args = append(args, "x")
	}
	if flag != "" {
		if v, ok := valueFlags[flag]; ok {
			flag += "=" + v
		}
		args = append(args, flag)
	}
	_, err = parse(name, spec, args)
	return err == nil
}

// helpTakes reports whether help reads flag as a flag of sub. help search takes any
// other argument as a word, so a flag it knows, alone, leaves it no word to search for
// and it asks for one.
func helpTakes(sub, flag string) bool {
	var out, errOut bytes.Buffer
	return Main([]string{"help", sub, flag}, strings.NewReader(""), &out, &errOut, nil) == exitInvalid &&
		strings.Contains(errOut.String(), searchUsage)
}

func TestCompatSurfaceParses(t *testing.T) {
	for _, name := range compatDirs(t) {
		t.Run(name, func(t *testing.T) {
			surface := filepath.Join(compatRoot, name, "cli.txt")
			data, err := os.ReadFile(surface)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) < 2 {
				t.Fatalf("%s is empty", surface)
			}
			if missing := missingSurface(lines, deprecations); len(missing) > 0 {
				t.Errorf("%s took these and this build does not: %q\n"+
					"keep the name, or add a row to deprecations (deprecation.go)", name, missing)
			}
		})
	}
}

func TestCompatSurfaceReportsMissing(t *testing.T) {
	lines := []string{"nosuch", "status --nosuch", "service nosuch", "help search --nosuch"}
	if got := missingSurface(lines, nil); !slices.Equal(got, lines) {
		t.Errorf("missing = %q, want all of %q", got, lines)
	}
	var table []deprecation
	for _, l := range lines {
		table = append(table, deprecation{l, "status", "0.3.0", "0.4.0"})
	}
	if got := missingSurface(lines, table); len(got) > 0 {
		t.Errorf("removed names are still reported: %q", got)
	}
}

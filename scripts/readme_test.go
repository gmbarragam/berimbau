package scripts

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

const installOneLiner = "curl -fsSL https://github.com/gmbarragam/berimbau/releases/latest/download/install.sh | sh"

// dependencyRows are the dependencies the README table must name, each with the phrases
// its row must also hold.
var dependencyRows = []struct {
	name    string
	phrases []string
}{
	{"git", []string{"required"}},
	{"python3", []string{"Claude runner kit"}},
	{"claude", []string{"Claude runner kit"}},
	{"gh", []string{"github template"}},
	{"systemd", []string{"berimbau service"}},
	{"ai-memory", []string{"ai-memory", `kind = "ai-memory"`}},
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// dependenciesSection is the text under "### Dependencies", up to the next heading.
func dependenciesSection(readme string) string {
	_, rest, ok := strings.Cut(readme, "### Dependencies\n")
	if !ok {
		return ""
	}
	var out []string
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(line, "#") {
			break
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// missingDependencies names each dependency with no table row in the Dependencies section
// that also holds its needed-by phrases.
func missingDependencies(readme string) []string {
	var rows []string
	for _, line := range strings.Split(dependenciesSection(readme), "\n") {
		if strings.HasPrefix(line, "|") {
			rows = append(rows, line)
		}
	}
	var missing []string
	for _, d := range dependencyRows {
		found := false
		for _, row := range rows {
			ok := strings.Contains(row, d.name)
			for _, p := range d.phrases {
				ok = ok && strings.Contains(row, p)
			}
			if ok {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, d.name)
		}
	}
	return missing
}

func TestReadmeNamesEveryDependency(t *testing.T) {
	readme := readFile(t, "../README.md")
	missing := missingDependencies(readme)
	for _, d := range dependencyRows {
		t.Run(d.name, func(t *testing.T) {
			for _, m := range missing {
				if m == d.name {
					t.Errorf("README Dependencies table has no row for %q with %q", d.name, d.phrases)
				}
			}
		})
	}
}

func TestReadmeDependencyRowsAreInOneTable(t *testing.T) {
	section := dependenciesSection(readFile(t, "../README.md"))
	n := 0
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "|---") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("Dependencies section has %d tables, want 1", n)
	}
	var systemd string
	for _, line := range strings.Split(section, "\n") {
		if strings.HasPrefix(line, "|") && strings.Contains(line, "systemd") {
			systemd = line
		}
	}
	for _, want := range []string{"macOS", "launchd", "berimbau serve"} {
		if !strings.Contains(systemd, want) {
			t.Errorf("systemd row lacks %q: %q", want, systemd)
		}
	}
}

func TestReadmeInstallOrder(t *testing.T) {
	readme := readFile(t, "../README.md")
	one := strings.Index(readme, installOneLiner)
	up := strings.Index(readme, "berimbau upgrade")
	build := strings.Index(readme, "go build")
	if one < 0 {
		t.Fatalf("README lacks the install one-liner %q", installOneLiner)
	}
	if !(one < up && up < build) {
		t.Errorf("want install.sh (%d) < berimbau upgrade (%d) < go build (%d)", one, up, build)
	}
}

// firstCardBlock is the first sh block under "## First card in five minutes", and the rest
// of that section after it.
func firstCardBlock(t *testing.T, readme string) (string, string) {
	t.Helper()
	_, section, ok := strings.Cut(readme, "\n## First card in five minutes\n")
	if !ok {
		t.Fatal("README has no section First card in five minutes")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	return nextShBlock(t, section)
}

// nextShBlock is the next sh block of text, and what follows it.
func nextShBlock(t *testing.T, text string) (string, string) {
	t.Helper()
	_, block, ok := strings.Cut(text, "\n```sh\n")
	block, rest, closed := strings.Cut(block, "\n```")
	if !ok || !closed {
		t.Fatal("the first card section lacks an sh code block")
	}
	return block, rest
}

// The section leads with the guided path, where init itself commits, activates and installs
// the service; the second block spells the same path out by hand.
func TestReadmeFirstCardPath(t *testing.T) {
	readme := readFile(t, "../README.md")
	guided, rest := firstCardBlock(t, readme)
	byHand, _ := nextShBlock(t, rest)
	for _, path := range []struct {
		block string
		steps []string
	}{
		{guided, []string{"berimbau init ", "berimbau add", "berimbau status"}},
		{byHand, []string{"berimbau init --runner none", "git commit", "berimbau update --yes",
			"berimbau service install", "berimbau add", "berimbau status", "berimbau report"}},
	} {
		last := -1
		for _, step := range path.steps {
			at := strings.Index(path.block, step)
			if at <= last {
				t.Errorf("%q at %d, want it after %d (the order is %q)", step, at, last, path.steps)
			}
			last = at
		}
		if strings.Contains(path.block, "tick --watch") {
			t.Errorf("the first card path ticks by hand:\n%s", path.block)
		}
	}
	for _, manual := range []string{"--runner", "git commit", "berimbau update"} {
		if strings.Contains(guided, manual) {
			t.Errorf("the guided path asks for %q by hand:\n%s", manual, guided)
		}
	}
	if !strings.Contains(readme, "tick --watch") {
		t.Error("README no longer names tick --watch")
	}
}

func TestReadmeStatesLicense(t *testing.T) {
	if !strings.Contains(readFile(t, "../README.md"), "MIT") {
		t.Error("README does not state the MIT license")
	}
	if !strings.HasPrefix(readFile(t, "../LICENSE"), "MIT License") {
		t.Error("LICENSE does not begin with MIT License")
	}
}

func TestReadmeCheckDetectsMissingRow(t *testing.T) {
	readme := readFile(t, "../README.md")
	var kept []string
	for _, line := range strings.Split(readme, "\n") {
		if strings.HasPrefix(line, "| `gh`") {
			continue
		}
		kept = append(kept, line)
	}
	if got := missingDependencies(strings.Join(kept, "\n")); !reflect.DeepEqual(got, []string{"gh"}) {
		t.Errorf("without the gh row: got %v, want [gh]", got)
	}

	all := []string{"git", "python3", "claude", "gh", "systemd", "ai-memory"}
	if got := missingDependencies(""); !reflect.DeepEqual(got, all) {
		t.Errorf("empty README: got %v, want %v", got, all)
	}

	// gh named only outside the Dependencies section does not count.
	text := strings.Join(kept, "\n") + "\n\n## Elsewhere\n\n| `gh` | the github template |\n"
	if got := missingDependencies(text); !reflect.DeepEqual(got, []string{"gh"}) {
		t.Errorf("gh outside the section: got %v, want [gh]", got)
	}
}

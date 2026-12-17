package cli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// refusesJSON are the commands whose parser accepts --json (parse adds it to every
// spec) and whose run refuses it. Their help says so on a flag line.
var refusesJSON = []string{"report", "init", "graph", "serve", "notify-desktop"}

// helpFlags are the flags the lines of a help text name. A line names flags when it
// starts with two spaces and a "-": its leading list is the text up to the first run
// of two or more spaces, split at ", ". A bare "--" is not a flag.
func helpFlags(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "  -") {
			continue
		}
		list := line[2:]
		if at := regexp.MustCompile(`  +`).FindStringIndex(list); at != nil {
			list = list[:at[0]]
		}
		for _, item := range strings.Split(list, ", ") {
			word := strings.TrimLeft(strings.Fields(item + " x")[0], "-")
			if strings.HasPrefix(strings.TrimSpace(item), "-") && word != "" && !slices.Contains(out, word) {
				out = append(out, word)
			}
		}
	}
	return out
}

// parserFlags are the flags the parser of command name accepts; the interactive
// entry stands for its two spellings.
func parserFlags(name string) []string {
	if name == "help" {
		return slices.Clone(helpFlagNames)
	}
	spec, ok := commands[name]
	if !ok {
		spec = ownSpecs[name]
	}
	flags := strings.Fields(spec.flags)
	if name == "boards" {
		flags = append(flags, strings.Fields(scanSpec.flags)...) // `boards scan` parses its own
	}
	var out []string
	for _, f := range append(flags, "json") {
		if f == "interactive" {
			out = append(out, "interactive", "i")
			continue
		}
		out = append(out, f)
	}
	return out
}

// diffFlags is what the parser accepts and the help does not name (missing), and
// what the help names and the parser does not accept (extra).
func diffFlags(parser, help []string) (missing, extra []string) {
	for _, f := range parser {
		if !slices.Contains(help, f) {
			missing = append(missing, f)
		}
	}
	for _, f := range help {
		if !slices.Contains(parser, f) {
			extra = append(extra, f)
		}
	}
	return missing, extra
}

func TestHelpFlagsMatchParser(t *testing.T) {
	for _, name := range commandNames() {
		t.Run(name, func(t *testing.T) {
			file := "internal/cli/help/cmd-" + name + ".txt"
			missing, extra := diffFlags(parserFlags(name), helpFlags(helpText("cmd-"+name)))
			for _, f := range missing {
				t.Errorf("%s: the parser accepts --%s and %s names no flag line for it", name, f, file)
			}
			for _, f := range extra {
				t.Errorf("%s: %s names --%s and the parser does not accept it", name, file, f)
			}
		})
	}
}

func TestHelpFlagsParserSeesAFlag(t *testing.T) {
	for name, want := range map[string][]string{
		"report": {"pr-body", "json"},
		"status": {"mine", "done", "closed", "all", "json"},
		"inbox":  {"interactive", "i", "all"},
	} {
		got := parserFlags(name)
		for _, w := range want {
			if !slices.Contains(got, w) {
				t.Errorf("parserFlags(%s) = %v, want %q in it", name, got, w)
			}
		}
	}
	if got := parserFlags("report"); !slices.Equal(got, []string{"pr-body", "json"}) {
		t.Errorf("parserFlags(report) = %v, want [pr-body json]", got)
	}
}

func TestHelpFlagsExtraction(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{"  --json  print it\n", []string{"json"}},
		{"  --interactive, -i  act\n", []string{"interactive", "i"}},
		{"  --evidence <cmd>, --evidence-paths <paths>\n", []string{"evidence", "evidence-paths"}},
		{"  --interval  with --watch, the pause\n", []string{"interval"}},
		{"  --json  print it\n\n--other starts a description\n", []string{"json"}},
		{"", nil},
		{"  --json  a\n  --json  b\n", []string{"json"}},
		{"  --  words after it\n", nil},
	} {
		if got := helpFlags(c.text); !slices.Equal(got, c.want) {
			t.Errorf("helpFlags(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// TestHelpFlagsMutation checks the compare itself, so a drift in either direction
// is seen on every run.
func TestHelpFlagsMutation(t *testing.T) {
	spec := command{flags: "x"}
	parser := append(strings.Fields(spec.flags), "json")
	missing, extra := diffFlags(parser, helpFlags("  --json  print\n"))
	if fmt.Sprint(missing) != "[x]" || len(extra) != 0 {
		t.Errorf("flag x missing from help: missing %v extra %v", missing, extra)
	}
	missing, extra = diffFlags([]string{"json"}, helpFlags("  --json  print\n  --y  more\n"))
	if fmt.Sprint(extra) != "[y]" || len(missing) != 0 {
		t.Errorf("flag y only in help: missing %v extra %v", missing, extra)
	}
}

func TestRefusesJSONIsTrue(t *testing.T) {
	for _, name := range refusesJSON {
		t.Run(name, func(t *testing.T) {
			code, out, _ := run(name, "--json")
			if code != exitInvalid || out != "" {
				t.Errorf("%s --json: exit %d, stdout %q, want exit 1 and no output", name, code, out)
			}
			re := regexp.MustCompile(`(?m)^  --json  +not supported`)
			if !re.MatchString(helpText("cmd-" + name)) {
				t.Errorf("help %s has no flag line \"  --json  not supported...\"", name)
			}
		})
	}
}

func TestHelpNamesItsFlagsInASection(t *testing.T) {
	for _, name := range []string{"report", "stats", "lessons"} {
		text := helpText("cmd-" + name)
		flags := strings.Index(text, "\nflags:\n")
		example := strings.Index(text, "\nexample:\n")
		if flags < 0 || example < flags {
			t.Errorf("help %s: no line flags: before example:", name)
			continue
		}
		section := text[flags:example]
		for _, want := range []string{"\n  --json"} {
			if !strings.Contains(section, want) {
				t.Errorf("help %s: no %q line in its flags section", name, want)
			}
		}
		if name != "report" && !strings.Contains(section, "\n  --since") {
			t.Errorf("help %s: no \"  --since\" line in its flags section", name)
		}
	}
}

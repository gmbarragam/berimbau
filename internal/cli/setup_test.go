package cli

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const setupGuide = "../../docs/agent-setup.md"

func readSetupGuide(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(setupGuide)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestHelpSetupPrintsTheGuide(t *testing.T) {
	code, out, errs := run("help", "setup")
	if code != exitOK || errs != "" {
		t.Fatalf("help setup: exit %d, stderr %q", code, errs)
	}
	if out != readSetupGuide(t) {
		t.Error("help setup differs from docs/agent-setup.md")
	}
}

// codeOf is the code of a Markdown text: each line of a fenced block and each inline
// span, which may wrap.
func codeOf(markdown string) (code []string) {
	var prose strings.Builder
	fenced := false
	for _, line := range strings.Split(markdown, "\n") {
		switch {
		case strings.HasPrefix(strings.TrimSpace(line), "```"):
			fenced = !fenced
		case fenced:
			code = append(code, line)
		default:
			prose.WriteString(line + " ")
		}
	}
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(prose.String(), -1) {
		code = append(code, m[1])
	}
	return code
}

var (
	// A quoted word stays one word, so a commit message is not read as a command.
	shellWord  = regexp.MustCompile(`"[^"]*"|'[^']*'|&&|[;|]|[^\s;|&"']+`)
	assignment = regexp.MustCompile(`^\w+=`)
	longFlag   = regexp.MustCompile(`--[a-z][a-z-]*`)
)

// commandFlags are the long flags the command takes.
func commandFlags(name string) []string {
	flags := []string{"--help"}
	if cmd, ok := commands[name]; ok {
		for _, f := range append(strings.Fields(cmd.flags), "json") {
			flags = append(flags, "--"+f)
		}
		return flags
	}
	return append(flags, longFlag.FindAllString(helpText("cmd-"+name), -1)...)
}

// checkGuide reports what the code of a Markdown text asks of berimbau that the binary
// does not have, and how many invocations of berimbau it read.
func checkGuide(markdown string) (problems []string, invocations int) {
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	for _, line := range codeOf(markdown) {
		words := shellWord.FindAllString(line, -1)
		if len(words) > 0 && strings.HasPrefix(words[0], "--") {
			flag, _, _ := strings.Cut(words[0], "=")
			if !slices.ContainsFunc(commandNames(), func(n string) bool { return slices.Contains(commandFlags(n), flag) }) {
				report("flag %s is no command's", flag)
			}
			continue
		}
		var segment []string
		for _, w := range append(words, ";") {
			if w != "&&" && w != ";" && w != "|" {
				segment = append(segment, w)
				continue
			}
			args := segment
			segment = nil
			for len(args) > 0 && assignment.MatchString(args[0]) {
				args = args[1:]
			}
			if len(args) < 2 || path.Base(args[0]) != "berimbau" {
				continue
			}
			invocations++
			name, rest := args[1], args[2:]
			switch {
			case strings.HasPrefix(name, "<"):
				continue
			case name == "--help" || name == "-h":
				continue
			case !slices.Contains(commandNames(), name):
				report("command %s does not exist", name)
				continue
			}
			for _, arg := range rest {
				if arg == "--" || strings.HasPrefix(arg, "#") {
					break
				}
				flag, _, _ := strings.Cut(arg, "=")
				switch {
				case strings.HasPrefix(arg, "<"):
				case strings.HasPrefix(arg, "--"):
					if !slices.Contains(commandFlags(name), flag) {
						report("command %s has no flag %s", name, flag)
					}
				case name == "help" && !slices.Contains(topics, arg) && !slices.Contains(commandNames(), arg):
					report("topic %s does not exist", arg)
				}
			}
		}
	}
	return problems, invocations
}

func TestSetupGuideNamesOnlyWhatTheBinaryHas(t *testing.T) {
	problems, invocations := checkGuide(readSetupGuide(t))
	for _, p := range problems {
		t.Error("docs/agent-setup.md: " + p)
	}
	if invocations == 0 {
		t.Error("read no invocation of berimbau: the checker is broken")
	}
}

func TestSetupGuideCheckerReports(t *testing.T) {
	for _, c := range []struct {
		in          string
		want        []string
		invocations int
	}{
		{"`berimbau nope`", []string{"command nope does not exist"}, 1},
		{"`berimbau update --force`", []string{"command update has no flag --force"}, 1},
		{"`~/.local/bin/berimbau tick --watc`", []string{"command tick has no flag --watc"}, 1},
		{"`berimbau help nope`", []string{"topic nope does not exist"}, 1},
		{"`--nope`", []string{"flag --nope is no command's"}, 0},
		{"```sh\ngit add .berimbau && berimbau bogus\n```", []string{"command bogus does not exist"}, 1},
		{"`claude --version`", nil, 0},
		{"`.berimbau/pi/`", nil, 0},
		{"`git commit -m \"add berimbau board\"`", nil, 0},
		{"`berimbau help <topic>`", nil, 1},
		{"`berimbau new \"a; b\" --take`", nil, 1},
		{"", nil, 0},
	} {
		problems, invocations := checkGuide(c.in)
		if !slices.Equal(problems, c.want) || invocations != c.invocations {
			t.Errorf("%q: %q and %d invocations, want %q and %d", c.in, problems, invocations, c.want, c.invocations)
		}
	}
}

func TestSetupGuideIsPlain(t *testing.T) {
	text := readSetupGuide(t)
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimRight(line, " \t") != line {
			t.Errorf("line %d has trailing space", i+1)
		}
		if strings.ContainsFunc(line, func(r rune) bool { return r > 126 || r < 32 }) {
			t.Errorf("line %d is not plain ASCII", i+1)
		}
	}
	if !strings.HasSuffix(text, "\n") {
		t.Error("the guide does not end with a newline")
	}
}

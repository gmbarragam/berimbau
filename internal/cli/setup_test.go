package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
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
			// What follows `help search` are words, not topics.
			search := name == "help" && len(rest) > 0 && rest[0] == "search"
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
				case name == "help" && !search && !slices.Contains(topics, arg) && !slices.Contains(commandNames(), arg):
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
		{"`berimbau help search <words>`", nil, 1},
		{"`berimbau help search gate`", nil, 1},
		{"`berimbau help search --nope`", []string{"command help has no flag --nope"}, 1},
		{"`berimbau add \"a; b\"`", nil, 1},
		{"", nil, 0},
	} {
		problems, invocations := checkGuide(c.in)
		if !slices.Equal(problems, c.want) || invocations != c.invocations {
			t.Errorf("%q: %q and %d invocations, want %q and %d", c.in, problems, invocations, c.want, c.invocations)
		}
	}
}

// flat is s with every run of white space as one space, so a wrapped phrase matches.
func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

// guideSection is the guide's section whose heading starts "## <n>. ", as written.
func guideSection(t *testing.T, n int) string {
	t.Helper()
	_, rest, ok := strings.Cut(readSetupGuide(t), fmt.Sprintf("\n## %d. ", n))
	if !ok {
		t.Fatalf("the guide has no section %d", n)
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	return section
}

// guideSays fails for each part that text, white space collapsed, does not hold.
func guideSays(t *testing.T, text string, parts ...string) {
	t.Helper()
	text = flat(text)
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("the guide does not say %q", p)
		}
	}
}

func TestSetupGuideAsksForTheTestCommand(t *testing.T) {
	real := flat(guideSection(t, 5))
	test, run := strings.Index(real, `--test "<command>"`), strings.Index(real, "```sh berimbau init")
	if test < 0 || run < 0 || test > run {
		t.Errorf(`--test "<command>" at %d, want it before the init block at %d`, test, run)
	}
	guideSays(t, real, "Never finish setup with the tests check unwired without saying so in your final report")
}

func TestSetupGuideRunsTheTestCommand(t *testing.T) {
	before, _, ok := strings.Cut(flat(guideSection(t, 5)), "```sh berimbau init")
	if !ok {
		t.Fatal("section 5 has no init block")
	}
	guideSays(t, before, "run it once", "exits 0", "blocks every card")
}

func TestSetupGuideMissingHarness(t *testing.T) {
	guideSays(t, guideSection(t, 3), "exit 127", "tell the person", "log in first", "cards fail until",
		"`--runner none`", "stop before the real setup",
		"already said which harness and asked for the real setup", "do the real setup with that harness anyway",
		"cards park", "no answer", "trial result", "exact command")
}

func TestSetupGuideExit127IsNotInstalled(t *testing.T) {
	guideSays(t, guideSection(t, 1), "exit 127", "not installed", "not an error to stop on")
}

// internal/archtest finds a removed name after "berimbau"; the guide's code must not name
// one alone either.
func TestSetupGuideUsesCurrentNames(t *testing.T) {
	guide := readSetupGuide(t)
	for old := range removed {
		if regexp.MustCompile(`berimbau ` + old + `\b`).MatchString(flat(guide)) {
			t.Errorf("the guide says berimbau %s", old)
		}
		for _, c := range codeOf(guide) {
			if words := strings.Fields(c); len(words) > 0 && words[0] == old {
				t.Errorf("the guide names %s in %q", old, c)
			}
		}
	}
}

func TestSetupGuideAddNeedsConsent(t *testing.T) {
	consent := guideSection(t, 6)
	guideSays(t, consent, "`berimbau add \"<title>\"`", "takes it in this checkout", "only when the person agrees")
	if strings.Contains(consent, "--take") {
		t.Error("section 6 says --take, which add does not have")
	}
}

func TestSetupGuideSaysReadAllOfInit(t *testing.T) {
	guideSays(t, guideSection(t, 4), "read all of init's output",
		"`platform`", "`test command:`", "`registered`", "the config line", "every `warning:`")
}

const updateLine = `out=$(mktemp); berimbau update --yes >"$out" 2>&1; code=$?; tail -n 3 "$out"; rm -f "$out"; echo "update exit $code"`

func TestSetupGuideShortensUpdate(t *testing.T) {
	for _, n := range []int{4, 5} {
		guideSays(t, guideSection(t, n), updateLine, "update exit 0", "is active")
	}
	// A pipeline's status is its last command's: a failed update would read as success.
	if strings.Contains(flat(readSetupGuide(t)), "update --yes | tail") {
		t.Error("the guide pipes update into tail, which hides its exit code")
	}
}

func TestSetupGuideUpdateKeepsExitCode(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on PATH")
	}
	var lines []string
	for _, c := range codeOf(readSetupGuide(t)) {
		if strings.Contains(c, "berimbau update --yes >") {
			lines = append(lines, c)
		}
	}
	if len(lines) == 0 {
		t.Fatal("the guide's code has no line that runs `berimbau update --yes >`")
	}
	for _, status := range []int{3, 0} {
		bin := t.TempDir()
		fake := fmt.Sprintf("#!/bin/sh\nprintf 'one\\ntwo\\nthree\\n'\nprintf 'four\\nfive\\n' >&2\nexit %d\n", status)
		if err := os.WriteFile(filepath.Join(bin, "berimbau"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			cmd := exec.Command(sh, "-c", line)
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "TMPDIR="+t.TempDir())
			out, err := cmd.CombinedOutput()
			want := fmt.Sprintf("three\nfour\nfive\nupdate exit %d\n", status)
			if err != nil || string(out) != want {
				t.Errorf("update exits %d: %q printed %q (%v), want %q", status, line, out, err, want)
			}
		}
	}
}

func TestSetupGuideQuotesNoConfigLine(t *testing.T) {
	guide := readSetupGuide(t)
	for _, c := range codeOf(guide) {
		if strings.Contains(flat(c), "with auto_take = true") {
			t.Errorf("quoted as if init printed it on one line: %q", c)
		}
	}
	guideSays(t, guide, "init wrote a new config with auto_take = true")
}

func TestSetupGuideIdentityComesFirst(t *testing.T) {
	guide := flat(readSetupGuide(t))
	edit, first := strings.Index(guide, `identity = "github:<login>" [store]`), strings.Index(guide, `berimbau add "`)
	if edit < 0 || first < 0 || edit > first {
		t.Errorf("the identity edit is at %d, want it before the first berimbau add at %d", edit, first)
	}
	guideSays(t, guideSection(t, 3), "`berimbau init` writes `identity = \"local:<user>\"`",
		"replace that line before the first card", "before the first command that needs it: `berimbau update`",
		"above the first `[table]` line", `identity = "github:<login>" [store]`,
		"with no table, the line goes at the end", "replacing `# identity = \"github:your-login\"`")
	trial := flat(guideSection(t, 4))
	step, block := strings.Index(trial, "Settle the identity now"), strings.Index(trial, "```sh git add")
	if step < 0 || block < 0 || step > block {
		t.Errorf("step 4: the identity at %d, want it before the trial's commands at %d", step, block)
	}
}

func TestSetupGuideRemovesOneBoardTable(t *testing.T) {
	guideSays(t, guideSection(t, 4), "Run `berimbau boards remove <path>` for this project",
		"drops only this project's table", "`already registered`, the entry was not yours: leave it", "exits 0")
}

func TestSetupGuideNamesTrialLeftovers(t *testing.T) {
	guideSays(t, guideSection(t, 4), "XDG_STATE_HOME", "launch.lock", "`wake`", "trees/", "rmdir", "no command to remove them",
		"The empty directory is expected", "safe to remove",
		"`created .gitignore`: delete the file", "`added ... to .gitignore`: delete only the lines it names", "`not changed`: leave the file")
}

func TestSetupGuideNamesReleaseURL(t *testing.T) {
	guideSays(t, guideSection(t, 2), "BERIMBAU_RELEASE_URL", "berimbau_<os>_<arch>.tar.gz", "checksums.txt", "install.sh")
}

// An agent with a terminal would be asked, and wait: every install it is told to run
// sets the variable on the sh side of the pipe.
func TestSetupGuideInstallAsksNothing(t *testing.T) {
	installs := 0
	for _, c := range codeOf(guideSection(t, 2)) {
		_, sh, piped := strings.Cut(c, "|")
		if !piped || !strings.HasSuffix(sh, " sh") {
			continue
		}
		installs++
		if !strings.HasPrefix(sh, " BERIMBAU_SETUP= ") {
			t.Errorf("the install may ask: %q", c)
		}
	}
	if installs != 3 {
		t.Errorf("read %d installs, want the release, mirror and wget forms", installs)
	}
}

func TestSetupGuideDevBuildIsNotUpgraded(t *testing.T) {
	guideSays(t, guideSection(t, 2), "starts with `dev`", "`dev (commit unknown)`", "from source", "prerelease",
		"do not run `berimbau upgrade` or `install.sh` over it unless the person asks")
}

func TestSetupGuideUpgradesAnOldBinary(t *testing.T) {
	install := guideSection(t, 2)
	// Not "releases/latest" alone: the installer's URL holds that too.
	guideSays(t, install, "%{url_effective}\\n' https://github.com/gmbarragam/berimbau/releases/latest ```", "`berimbau upgrade`")
	if strings.Contains(flat(install), "already works, skip the download") {
		t.Error("section 2 skips the download whatever the version is")
	}
}

func TestSetupGuideKeepsTheNoneTrial(t *testing.T) {
	guideSays(t, guideSection(t, 4), "keep it and go to step 6")
}

func TestSetupGuideWiresTheKeptTrialsTests(t *testing.T) {
	// "Otherwise say ... not wired" read as the report for a trial that had --test.
	guideSays(t, guideSection(t, 4), "If `init` ran without `--test`, wire the tests check: edit `.berimbau/checks/tests`",
		"runs the test command in `$BERIMBAU_WORKSPACE` and exits with its status",
		"If you do not wire it, say in your final report that tests are not wired")
}

func TestSetupGuideKeptTrialKeepsRunning(t *testing.T) {
	// The kept trial skips step 5, where the service or serve choice is applied.
	guideSays(t, guideSection(t, 4), "Apply the step 3 choice to keep the board running, as the last paragraph of step 5 says")
	guideSays(t, guideSection(t, 5), "Last, the choice of step 3 to keep the board running: `berimbau service install`")
}

func TestSetupGuideDefaultsToTheService(t *testing.T) {
	ask := guideSection(t, 3)
	guideSays(t, ask, "Default: `berimbau service install`", "`berimbau serve`, in a terminal the person keeps open, on macOS")
	if strings.Contains(flat(ask), "Default: by hand") {
		t.Error("section 3 still defaults to ticking by hand")
	}
	guideSays(t, guideSection(t, 4), "berimbau tick --watch", "the trial installs no service")
}

func TestSetupGuideShowsAGate(t *testing.T) {
	guideSays(t, guideSection(t, 4), `gate = "human"`, "`berimbau help cards`")
}

func TestSetupGuideEndsByTellingThePerson(t *testing.T) {
	_, last, ok := strings.Cut(readSetupGuide(t), "\n## 8. Tell the person\n")
	if !ok {
		t.Fatal("the guide has no section 8, Tell the person")
	}
	if strings.Contains(last, "\n## ") {
		t.Error("section 8 is not the last section")
	}
	guideSays(t, last, "cards now move across the board's steps", "Agents run each step", "checks decide", "`.berimbau/`",
		"`berimbau add \"<title>\"`", "`berimbau status`", "`berimbau inbox`", "`berimbau ok <card>`",
		"`berimbau back <card> <reason>`", "`berimbau help`", "`berimbau help search <words>`",
		"do not run `add`, `ok` or `back` yourself")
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

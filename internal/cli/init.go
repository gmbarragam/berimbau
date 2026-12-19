package cli

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"berimbau"
	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/flow"
	"berimbau/kit/runner"
)

// The files `berimbau init` writes. initfiles/shared/ holds what both templates have
// (all/ for any runner, claude/ and none/ for one), initfiles/local/ and github/
// hold each platform's board.toml and its own files, and initfiles/auto-merge/ holds
// what --auto-merge adds to the merger and merged check of the root package. Their
// @NAME@ placeholders are replaced as plain text, so an agent file keeps {{card_id}} for the kit. The runner
// is not among them: kit/runner embeds it itself, and it is the one file whose
// placeholders are not replaced.
//
//go:embed initfiles
var initFiles embed.FS

// ignored are the local data directories of a project: never part of the flow.
var ignored = []string{".berimbau/runs/", ".berimbau/store/"}

const initUsage = "berimbau init [--platform local|github] [--runner claude|none] [--test <cmd>] [--evidence <cmd> --evidence-paths <paths>] [--repo <name>=<remote> --repo-test <name>=<cmd>]... [--auto-merge]"

// noLocalMerge is why --auto-merge and the local platform do not go together.
const noLocalMerge = "--auto-merge needs a GitHub repository: the merge step merges a pull request with gh, and the local platform has none"

// runners are the values of --runner.
var runners = []string{"claude", "none"}

// initOptions is what the files are filled with.
type initOptions struct {
	runner        string     // claude | none
	platform      string     // "" (pick) | local | github
	test          string     // "" ⇒ detect
	evidence      string     // evidence command; "" ⇒ evidence not wired
	evidencePaths string     // space-separated paths, relative to the root
	base          string     // the base branch, detected
	autoMerge     bool       // add the merge step, its door script and its policy, off
	platformWhy   string     // the guide's reason for platform; "" ⇒ init's own
	testFrom      string     // where the guide got test; "" ⇒ --test
	repos         []initRepo // the other repositories; any ⇒ [repos]
	hub           string     // the hub's name in [repos], set when repos is not empty
}

// initFile is one file init writes, relative to the project root.
type initFile struct {
	path string
	data []byte
	mode os.FileMode
}

// initPlan is every file init writes under .berimbau/ for o, whose platform is picked.
func initPlan(o initOptions) ([]initFile, error) {
	remote := "no"
	if o.platform == platformGithub {
		remote = "yes"
	}
	runnerKey, md := "", ""
	if o.runner == "claude" {
		runnerKey = "\n# runner runs the .md agents and checks of this board: .berimbau/runners/claude (the\n" +
			"# Claude kit; it needs python3 and the claude CLI on PATH). Agent file keys: berimbau help agents\n" +
			"runner = \"claude\"\n"
		md = ".md"
	}
	after, whoMerges := "", "A card ends with a green PR; you merge it."
	validate, merge := "a green PR is where the card ends; you merge it", ""
	if o.autoMerge {
		after = "merge -> "
		whoMerges = "A card ends with a merged PR: the merge step\n" +
			"# merges a two-way door when .berimbau/auto-merge allows it, and you merge the rest."
		validate = "a green PR, which the merge step takes"
		merge = `
next = "merge"

# Merges a two-way door (.berimbau/two-way-door) while .berimbau/auto-merge on the base
# branch says enabled = true; otherwise the card waits for you. It does not wait for CI:
# require CI with branch protection, or add a CI check to enter.
[[step]]
id = "merge"
role = "execution"
agents = [{ name = "merger" }]
enter = [{ check = "pr-synced" }]   # the default board has no CI check
exit = [{ check = "merged" }]`
	}
	fill := strings.NewReplacer(
		"@AFTER@", after,
		"@WHO_MERGES@", whoMerges,
		"@VALIDATE@", validate,
		"@MERGE@", merge,
		"@REVIEW_BY@", time.Now().AddDate(0, 0, 30).Format(time.DateOnly),
		"@BASE@", o.base,
		"@BASE_SH@", shQuote(o.base),
		"@REMOTE@", remote,
		"@TEST@", testLines(o.test),
		"@RUNNER@", runnerKey,
		"@MD@", md,
		"@EVIDENCE@", evidenceEntry(o.evidence, o.evidencePaths),
	)

	var files []initFile
	add := func(from, to string) error {
		data, err := initFiles.ReadFile(from)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o755)
		if strings.HasSuffix(to, ".md") || strings.HasSuffix(to, ".toml") || to == "auto-merge" {
			mode = 0o644
		}
		files = append(files, initFile{path.Join(".berimbau", to), []byte(fill.Replace(string(data))), mode})
		return nil
	}
	if err := add("initfiles/"+o.platform+"/board.toml", "board.toml"); err != nil {
		return nil, err
	}
	if len(o.repos) > 0 {
		files[0].data = append(files[0].data, reposTable(o.hub, o.test, o.repos)...)
	}
	for _, root := range []string{"initfiles/shared/all", "initfiles/shared/" + o.runner, "initfiles/" + o.platform + "/" + o.runner} {
		err := fs.WalkDir(initFiles, root, func(p string, d fs.DirEntry, err error) error {
			switch {
			case p == root && errors.Is(err, fs.ErrNotExist):
				return nil // this template has nothing of its own for this runner
			case err != nil || d.IsDir():
				return err
			}
			to := strings.TrimPrefix(p, root+"/")
			// Given a --test, the echo board runs it, with the claude runner's tests check.
			if o.runner == "none" && (o.test != "" || len(o.repos) > 0) && to == "checks/tests" {
				p = "initfiles/shared/claude/checks/tests"
			}
			return add(p, to)
		})
		if err != nil {
			return nil, err
		}
	}
	if o.runner == "claude" {
		files = append(files, initFile{".berimbau/runners/claude", runner.Script, 0o755})
	}
	if o.autoMerge {
		merger, err := berimbau.Merger(o.base, ".berimbau/two-way-door")
		if err != nil {
			return nil, err
		}
		files = append(files,
			initFile{".berimbau/agents/merger", merger, 0o755},
			initFile{".berimbau/checks/merged", berimbau.MergedCheck, 0o755})
		for _, name := range []string{"two-way-door", "auto-merge"} {
			if err := add("initfiles/auto-merge/"+name, name); err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(files, func(a, b initFile) int { return strings.Compare(a.path, b.path) })
	return files, nil
}

// shQuote is s as one word of a sh script.
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// testLines is the part of checks/tests that runs the tests, in a subshell so that the
// script reads the status whatever the command is.
func testLines(command string) string {
	if command != "" {
		return "(\n" + command + "\n) 2>&1"
	}
	return `# init could not tell how this project is tested: put the command that does in place
# of the lines between the parentheses. Until then this runs scripts/test if it appears.
(
if [ -x scripts/test ]; then
	scripts/test
else
	echo "NOT CHECKED: no test command. Put it in .berimbau/checks/tests, or add scripts/test."
fi
) 2>&1`
}

// evidenceEntry is the line of an exit array that wires the evidence check, commented
// out when init was given no command.
func evidenceEntry(command, paths string) string {
	entry := func(command, paths string) string {
		return fmt.Sprintf(`{ check = "evidence", params = { command = %s, paths = %s } },`, tomlString(command), tomlString(paths))
	}
	if command != "" {
		return "  " + entry(command, paths)
	}
	return "  # Evidence: uncomment, and say which command shows the change working and which paths\n" +
		"  # need it. The agent runs it with: sh .berimbau/bin/evidence '<command>'\n" +
		"  # " + entry("sh scripts/evidence", "src")
}

// tomlString is s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// initArgs reads init's command line.
func initArgs(args []string) (initOptions, error) {
	a, err := parse("init", ownSpecs["init"], args)
	o := initOptions{runner: a.runner, platform: a.platform, test: a.test, evidence: a.evidence, evidencePaths: a.evidencePaths, autoMerge: a.autoMerge}
	if err == nil {
		o.repos, err = parseRepos(a.repos, a.repoTests)
	}
	switch {
	case err != nil:
	case a.json:
		err = errors.New("init has no --json")
	case !slices.Contains(runners, o.runner):
		err = fmt.Errorf("--runner %q must be claude or none", o.runner)
	case o.platform != "" && !slices.Contains(platforms, o.platform):
		err = fmt.Errorf("--platform %q must be local or github", o.platform)
	case o.autoMerge && o.platform == platformLocal:
		err = errors.New(noLocalMerge)
	case strings.ContainsAny(o.test+o.evidence+o.evidencePaths, "\r\n"):
		err = errors.New("--test, --evidence and --evidence-paths are one line each")
	case (strings.TrimSpace(o.evidence) == "") != (strings.TrimSpace(o.evidencePaths) == ""):
		err = errors.New("--evidence and --evidence-paths go together")
	}
	// Blanks are no command: a subshell of them is a syntax error in sh.
	if strings.TrimSpace(o.test) == "" {
		o.test = ""
	}
	if strings.TrimSpace(o.evidence) == "" {
		o.evidence, o.evidencePaths = "", ""
	}
	return o, err
}

// initCmd runs `berimbau init` in the working directory. With no argument at all, on a
// terminal and outside an agent or a check, it asks (initguide.go).
func initCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	o, err := initArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau init: %v\nusage: %s\n", err, initUsage)
		return exitInvalid
	}
	wd, err := os.Getwd()
	if err == nil {
		if len(args) == 0 && isTerminal(stdin) && isTerminal(stdout) && os.Getenv("BERIMBAU_CONTRACT") == "" {
			err = initGuide(ctx, wd, o, newGuide(stdin, stdout), newRepo)
		} else {
			err = initBoard(ctx, wd, o, stdout, newRepo)
		}
	}
	return exitCode(stderr, "init", err)
}

// initBoard is init with no questions: it writes the board and says what to do next.
func initBoard(ctx context.Context, dir string, o initOptions, stdout io.Writer, newRepo NewRepo) error {
	origin, err := initPreflight(ctx, dir, newRepo)
	if err != nil {
		return err
	}
	o.base = origin.Base
	o, gitignore, err := writeBoard(ctx, dir, origin.URL, o, stdout, nil)
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, nextSteps(o, gitignore))
	return nil
}

// initPreflight refuses a directory init cannot write a board in, and reads its origin.
func initPreflight(ctx context.Context, dir string, newRepo NewRepo) (flow.Origin, error) {
	if found, err := findProject(dir); err == nil {
		return flow.Origin{}, fmt.Errorf("%s already has a .berimbau/: init never overwrites a board", found)
	}
	repo := newRepo(dir)
	local, err := repo.Local(ctx)
	if err != nil {
		return flow.Origin{}, err
	}
	if local.Problem == flow.NotGit {
		return flow.Origin{}, fmt.Errorf("%s is not in a git repository: run git init first, a board is versioned with the code", dir)
	}
	return repo.Origin(ctx)
}

// writeBoard writes the board o describes, registers it, writes config.toml and reports
// all of it on stdout, without the next steps. It returns o with the platform and the
// test command it settled on. o.base is set; originURL is the origin remote's. offer is
// initConfig's; nil is plain init.
func writeBoard(ctx context.Context, dir, originURL string, o initOptions, stdout io.Writer, offer notifierOffer) (initOptions, ignoreChange, error) {
	none := ignoreChange{}
	why, warnings := "forced by --platform", []string(nil)
	if o.platformWhy != "" {
		why = o.platformWhy
	}
	switch o.platform {
	case "":
		usable, reason := githubUsable(ctx, dir, originURL)
		o.platform, why = platformLocal, reason
		if usable {
			o.platform = platformGithub
		}
	case platformGithub:
		if usable, reason := githubUsable(ctx, dir, originURL); !usable {
			warnings = append(warnings, "the pr, review and validate steps need an origin on github.com and gh installed and\n"+
				"         logged in (gh auth login): "+reason)
		}
	}

	if o.autoMerge && o.platform == platformLocal {
		return o, none, fmt.Errorf("%s (%s)", noLocalMerge, why)
	}

	if len(o.repos) > 0 {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return o, none, err
		}
		o.hub = hubName(abs)
		if slices.ContainsFunc(o.repos, func(r initRepo) bool { return r.name == o.hub }) {
			return o, none, fmt.Errorf("--repo %s: that is this project's name in [repos]; give the other another one", o.hub)
		}
	}

	var tests string
	switch {
	case o.test != "":
		from := o.testFrom
		if from == "" {
			from = "--test"
		}
		tests = o.test + " (from " + from + ")"
	case o.runner == "none" && len(o.repos) > 0:
		tests = "each repository's own (--repo-test); none for this project (pass --test <cmd> to run one)"
	case o.runner == "none":
		tests = "not run (runner none: the tests check only echoes; pass --test <cmd> to run one)"
	default:
		command, from := detectTest(dir)
		o.test, tests = command, command+" (from "+from+")"
		if command == "" {
			tests = "not detected"
			warnings = append(warnings, "init cannot tell how this project is tested: .berimbau/checks/tests passes without\n"+
				"         checking until you put the command there (or add scripts/test)")
		}
	}

	files, err := initPlan(o)
	if err != nil {
		return o, none, err
	}
	if err := writeInitFiles(dir, files); err != nil {
		os.RemoveAll(filepath.Join(dir, ".berimbau"))
		return o, none, err
	}
	gitignore, err := ignoreLocalData(filepath.Join(dir, ".gitignore"))
	if err != nil {
		return o, none, err
	}
	registered, err := registerBoard(dir)
	if err != nil {
		return o, none, fmt.Errorf("registered nothing: %w; .berimbau/ was written", err)
	}
	fmt.Fprintf(stdout, "platform %s: %s\ntest command: %s\n", o.platform, why, tests)
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	fmt.Fprintf(stdout, "created .berimbau/ with runner %s:\n", o.runner)
	for _, f := range files {
		fmt.Fprintf(stdout, "  %s\n", f.path)
	}
	fmt.Fprint(stdout, registered)
	said, err := initConfig(dir, o.runner, offer)
	fmt.Fprint(stdout, said)
	if err != nil {
		return o, none, err
	}
	return o, gitignore, nil
}

// registerBoard adds the project to boards.toml and returns the line init prints. With no
// home directory there is no file to write: it says nothing, as initConfig does.
func registerBoard(dir string) (string, error) {
	file, err := boards.DefaultPath()
	if err != nil {
		return "", nil
	}
	added, err := boards.AddReport(file, dir)
	if err != nil {
		return "", err
	}
	if !added {
		return fmt.Sprintf("already registered %s in %s\n", dir, file), nil
	}
	return fmt.Sprintf("registered %s in %s\n", dir, file), nil
}

// newConfig is the config.toml init writes for a person who has none. A config without
// auto_take has it off, so only a new file turns it on.
const newConfig = `# Each tick takes the free cards that fit this checkout. Every card taken runs an
# agent and spends tokens. auto_take = false turns this off. (berimbau help config)
auto_take = true
` + newIdentity

// newEchoConfig is newConfig for --runner none, whose agents cost nothing: nothing
// says the person wants cards that do cost to start by themselves.
const newEchoConfig = `# The agents of the board init wrote this for only echo: they spend no tokens.
# With auto_take = true each tick takes the free cards that fit by itself, which
# spends tokens on a board whose agents run a model. (berimbau help config)
auto_take = false
` + newIdentity

// newIdentity is the line of a new config.toml that a local: identity replaces.
const newIdentity = `# identity = "github:your-login"` + "\n"

// initIdentity settles who is acting with the config at path, which may not exist yet:
// the local: identity init is to write there, or "" when it writes none, and what to
// tell the person. Both are "" for a config that has an identity, and gh is not asked.
func initIdentity(path string) (id, say string) {
	var have struct {
		Identity string `toml:"identity"`
		Store    struct {
			Kind string `toml:"kind"`
		} `toml:"store"`
	}
	md, err := toml.DecodeFile(path, &have)
	loads := err == nil || errors.Is(err, fs.ErrNotExist)
	if loads && have.Identity != "" {
		return "", ""
	}
	// A key set to "" is not replaced (WriteIdentity), by init or on first use, and a
	// second identity line would not parse: only an edit of that line works.
	if loads && md.IsDefined("identity") {
		return "", fmt.Sprintf("\nfirst, say who you are: identity is empty in %s; set that line to\n  identity = \"github:your-login\"\n(berimbau help config)\n", path)
	}
	// The call first use makes: an installed gh may not be logged in.
	if login, err := ghLogin(); err == nil && login != "" {
		return "", fmt.Sprintf("\nyour identity will be taken from gh (gh api user) on first use and written to %s.\n", path)
	}
	// An ai-memory author must be the GitHub login, so no local: one fits it.
	if loads && have.Store.Kind != "ai-memory" {
		if u, err := user.Current(); err == nil {
			if id := config.LocalIdentity(u.Username); id != "" {
				return id, fmt.Sprintf("\nidentity = %q written to %s; edit that line to change it (berimbau help config)\n", id, path)
			}
		}
	}
	return "", needsIdentity(path)
}

// needsIdentity tells the person to add the identity line init did not write.
func needsIdentity(path string) string {
	return fmt.Sprintf("\nfirst, say who you are: %s needs the line\n  identity = \"github:your-login\"\n(berimbau help config)\n", path)
}

// notifierOffer says whether to add the desktop notifier; created is that init just
// wrote config.toml.
type notifierOffer func(created bool) (bool, error)

// initConfig writes config.toml when there is none, adds to one that exists only the
// identity it lacks (initIdentity) and the notifier offer says yes to, and returns what
// to tell the person, also when it fails. runner is the board's: what a card costs
// depends on it. offer is asked only when canOffer; nil is plain init, which adds the
// notifier to a new config and prints it for an existing one.
func initConfig(project, runner string, offer notifierOffer) (string, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return "", nil // no home directory: every other command says so
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	id, say := initIdentity(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		wrote := false
		if id != "" {
			// The board is written by now: a config that cannot be is advice, not a failure.
			wrote, err = config.WriteIdentity(path, func() string { return id })
			if !wrote {
				say = needsIdentity(path)
			}
			if err != nil {
				say = fmt.Sprintf("\n%s could not be written: %v", path, err) + say
			}
		}
		var have struct {
			AutoTake bool `toml:"auto_take"`
		}
		if _, err := toml.DecodeFile(path, &have); err != nil {
			return fmt.Sprintf("\n%s exists and was not changed; it does not load: %v\n", path, err) + say, nil
		}
		// The key may be there already, as false: a second line would not parse.
		state, how := "off", "set auto_take = true to turn it on"
		if have.AutoTake {
			state, how = "on: each tick takes free cards that fit, and each one spends tokens", "set auto_take = false to turn it off"
			if runner == "none" {
				state = "on: each tick takes free cards that fit. This board's agents only echo and spend no tokens,\n" +
					"and the setting is shared with your other boards"
			}
		}
		autoTake := fmt.Sprintf("auto-take is %s; %s.\n", state, how)
		added, notifier, err := offerNotifier(path, project, false, offer)
		if wrote || added {
			return say + autoTake + notifier, err
		}
		return fmt.Sprintf("\n%s exists and was not changed.\n", path) + autoTake + say + notifier, err
	}
	if err != nil {
		return "", err
	}
	text, wrote := newConfig, "  auto_take = true\neach tick takes free cards that fit, and each one runs an agent and spends tokens;\n"+
		"set auto_take = false there to turn it off.\n"
	if runner == "none" {
		text, wrote = newEchoConfig, "  auto_take = false\nthese agents only echo and spend no tokens. auto_take = true there lets each tick\n"+
			"take free cards that fit.\n"
	}
	if id != "" {
		text = strings.Replace(text, newIdentity, fmt.Sprintf("identity = %q\n", id), 1)
	}
	_, err = f.WriteString(text)
	if err := errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	_, notifier, err := offerNotifier(path, project, true, offer)
	return fmt.Sprintf("\nwrote %s with\n", path) + wrote + say + notifier, err
}

// offerNotifier adds the desktop notifier to the config at path when it may be offered
// and offer says so. It reports whether it wrote, and what to tell the person.
func offerNotifier(path, project string, created bool, offer notifierOffer) (added bool, say string, err error) {
	if !canOffer(path, project) {
		return false, "", nil
	}
	block, err := notifierBlock()
	if err != nil {
		return false, "", err
	}
	yes := created
	if offer != nil {
		if yes, err = offer(created); err != nil {
			return false, "", err
		}
	}
	switch {
	case yes:
		// The board is written by now: a config that cannot be is advice, not a failure.
		if err := appendNotifier(path, block); err != nil {
			return false, fmt.Sprintf("\n%s could not be written: %v\n", path, err), nil
		}
		return true, fmt.Sprintf("\nadded a [[notifier]] to %s: a desktop notification when a card waits for you\n"+
			"(berimbau help config)\n", path), nil
	case offer == nil:
		return false, fmt.Sprintf("\nfor a desktop notification when a card waits for you, add this to %s\n"+
			"(berimbau help config):\n\n%s", path, block), nil
	}
	return false, "", nil
}

func writeInitFiles(dir string, files []initFile) error {
	for _, f := range files {
		p := filepath.Join(dir, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, f.data, f.mode); err != nil {
			return err
		}
	}
	return nil
}

// ignoreChange is what ignoreLocalData did to .gitignore: it created the file, added
// lines to the one there was, or (the zero value) changed nothing.
type ignoreChange struct {
	created bool     // there was no file
	added   []string // the lines written
}

func (c ignoreChange) String() string {
	switch {
	case c.created:
		return "created .gitignore with " + strings.Join(c.added, " and ") + "."
	case len(c.added) > 0:
		return "added " + strings.Join(c.added, " and ") + " to .gitignore."
	}
	return ".gitignore already ignores " + strings.Join(ignored, " and ") + ": not changed."
}

// ignoreLocalData adds the lines of ignored that .gitignore lacks, creating it.
func ignoreLocalData(file string) (ignoreChange, error) {
	old, err := os.ReadFile(file)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return ignoreChange{}, err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(old), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	change := ignoreChange{created: missing}
	for _, l := range ignored {
		if !have[l] {
			change.added = append(change.added, l)
		}
	}
	if len(change.added) == 0 {
		return change, nil
	}
	add := strings.Join(change.added, "\n") + "\n"
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		add = "\n" + add
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return ignoreChange{}, err
	}
	_, err = f.WriteString(add)
	return change, errors.Join(err, f.Close())
}

func nextSteps(o initOptions, gitignore ignoreChange) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s\n", gitignore)
	if o.runner == "claude" {
		b.WriteString("\nThe agents run the claude CLI, which needs python3 and a login: that costs money. To\n" +
			"see a card go through for free, run init --runner none in another repository.\n")
	}
	commit := `git add .berimbau .gitignore && git commit -m "add berimbau board"`
	after := "When a card is done, review its branch card/<id8> and merge it locally:\n  git merge card/<id8>\n"
	if o.platform == platformGithub {
		commit += " && git push"
		after = "Commit and push the board: each card starts from origin/" + o.base + ".\n" +
			"A card ends at done with a green pull request; you merge it.\n"
	}
	// The echo agents commit nothing: there is no branch or pull request to promise.
	if o.runner == "none" {
		after = "When a card is done there is nothing to merge: these agents only echo and make no branch.\n" +
			"With the claude runner, each card ends on a branch card/<id8>.\n"
		if o.platform == platformGithub {
			after = "Commit and push the board: each card starts from origin/" + o.base + ".\n" +
				"A card ends at done with no pull request: these agents only echo.\n" +
				"With the claude runner, each card ends on a branch card/<id8> with a green pull request.\n"
		}
	}
	if o.autoMerge {
		after = "Commit and push the board: each card starts from origin/" + o.base + ".\n" +
			"auto-merge is off: a card waits for you at the merge step; merge its pull request, then\n" +
			"berimbau ok <card>. To turn it on: set enabled = true in .berimbau/auto-merge, commit and\n" +
			"push, then `berimbau update --yes` (the policy is part of .berimbau/, so cards hold\n" +
			"until you do).\n"
	}
	fmt.Fprintf(&b, `
next:
  %s
  berimbau update --yes           make the committed board the active flow
  berimbau service install        once per machine (macOS: berimbau serve)
  berimbau add "<title>"          create a card and run it from this checkout
  berimbau status                 where it is; finished cards: status --done
  berimbau tick --watch           instead of a service: this board, foreground

%s`, commit, after)
	b.WriteString("  the board is yours: edit .berimbau/board.toml and .berimbau/agents/, commit, then `berimbau update --yes` (berimbau help flow)\n")
	return b.String()
}

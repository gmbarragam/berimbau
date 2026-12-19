package cli

// The guided init: `berimbau init` with no argument, on a terminal, asks what it needs,
// fills initOptions from the answers, writes the board as init does and then takes the
// person to a running one.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"berimbau/internal/config"
	"berimbau/internal/flow"
	"berimbau/internal/systemd"
)

// boardCommitMessage is the message of the commit the guide makes.
const boardCommitMessage = "add berimbau board"

// trialTimeout bounds the trial card, so that a stuck one does not stall the setup.
const trialTimeout = 2 * time.Minute

// errNoAnswer is the end of the input where an answer was asked: never a default.
var errNoAnswer = errors.New("no answer (end of input): stopped")

// guide asks its questions on out and reads the answers from in. One reader serves them
// all, so that lines typed ahead are not lost.
type guide struct {
	in  *bufio.Reader
	out io.Writer
	// tty is the terminal the choices are picked on from a list, and width its columns;
	// nil means they are typed.
	tty   *os.File
	width func() int
}

// newGuide is the guide on stdin and stdout. The choices are lists only when both are
// terminals and TERM says the terminal can move the cursor.
func newGuide(stdin io.Reader, stdout io.Writer) guide {
	g := guide{in: bufio.NewReader(stdin), out: stdout}
	if term := os.Getenv("TERM"); term != "" && term != "dumb" && isTerminal(stdin) && isTerminal(stdout) {
		out := stdout.(*os.File) // isTerminal holds only for files
		g.tty, g.width = stdin.(*os.File), func() int { return windowSize(out).cols }
	}
	return g
}

// ask prints prompt and returns the line typed, trimmed.
func (g guide) ask(prompt string) (string, error) {
	fmt.Fprint(g.out, prompt)
	line, err := g.in.ReadString('\n')
	if err != nil {
		fmt.Fprintln(g.out)
		if errors.Is(err, io.EOF) {
			return "", errNoAnswer
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// choose asks for one of options; Enter is def, and why says why it is. A typed answer
// that is none of them is asked again.
func (g guide) choose(question, def, why string, options []option) (string, error) {
	values := make([]string, len(options))
	for i, o := range options {
		values[i] = o.value
	}
	question += " " + strings.Join(values, "|")
	if g.tty != nil {
		at := slices.Index(values, def)
		return g.pick(picker{question: question, options: options, cursor: at, def: at, why: why})
	}
	fmt.Fprintln(g.out, why)
	for {
		a, err := g.ask(fmt.Sprintf("%s [%s]: ", question, def))
		switch {
		case err != nil:
			return "", err
		case a == "":
			return def, nil
		case slices.Contains(values, strings.ToLower(a)):
			return strings.ToLower(a), nil
		}
		fmt.Fprintf(g.out, "answer %s\n", strings.Join(values, " or "))
	}
}

// confirm asks a yes or no question; Enter is def.
func (g guide) confirm(question string, def bool) (bool, error) {
	if g.tty != nil {
		at := 1
		if def {
			at = 0
		}
		a, err := g.pick(picker{question: question, options: []option{{value: "yes", label: "yes"}, {value: "no", label: "no"}},
			cursor: at, def: at})
		return a == "yes", err
	}
	hint := "[y/N]"
	if def {
		hint = "[Y/n]"
	}
	for {
		a, err := g.ask(question + " " + hint + " ")
		if err != nil {
			return false, err
		}
		switch strings.ToLower(a) {
		case "":
			return def, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		fmt.Fprintln(g.out, "answer y or n")
	}
}

// notifier is the guide's notifierOffer: it asks, for a new config as for one that was there.
func (g guide) notifier(bool) (bool, error) {
	fmt.Fprintln(g.out)
	return g.confirm("Notify you on this desktop when a card waits for you?", true)
}

// questions fills o from the person's answers. o.base is set.
func (g guide) questions(ctx context.Context, dir, originURL string, o initOptions) (initOptions, error) {
	usable, reason := githubUsable(ctx, dir, originURL)
	def := platformLocal
	if usable {
		def = platformGithub
	}
	platform, err := g.choose("Platform", def, fmt.Sprintf("platform: %s is the choice here: %s", def, reason), []option{
		{platformLocal, platformLocal, "no pull requests"},
		{platformGithub, platformGithub, "pull request steps through gh"},
	})
	if err != nil {
		return o, err
	}
	o.platform, o.platformWhy = platform, reason
	if platform != def {
		o.platformWhy = "your answer"
	}

	var missing []string
	for _, program := range []string{"claude", "python3"} {
		if _, err := exec.LookPath(program); err != nil {
			missing = append(missing, program)
		}
	}
	lack := strings.Join(missing, " and ") + " not on PATH"
	runnerDef, why := "claude", "runner: claude runs the agents with the claude CLI (costs tokens); none only echoes"
	if len(missing) > 0 {
		runnerDef, why = "none", "runner: none is the default: "+lack
	}
	if o.runner, err = g.choose("Runner", runnerDef, why, []option{
		{"claude", "claude", "runs the agents with the claude CLI (costs tokens)"},
		{"none", "none", "only echoes"},
	}); err != nil {
		return o, err
	}
	if o.runner == "claude" && len(missing) > 0 {
		fmt.Fprintf(g.out, "warning: %s: cards will park until the claude runner can run\n", lack)
	}

	command, from := detectTest(dir)
	var prompt string
	switch {
	case o.runner == "none" && command != "":
		prompt = fmt.Sprintf("Test command (runner none runs none by default; detected %s from %s; type one to run it): ", command, from)
		command = ""
	case o.runner == "none":
		prompt = "Test command (runner none runs none by default; type one to run it): "
	case command != "":
		prompt = fmt.Sprintf("Test command, from %s [%s]: ", from, command)
	default:
		prompt = "Test command (none detected; Enter leaves it unwired): "
	}
	typed, err := g.ask(prompt)
	switch {
	case err != nil:
		return o, err
	case typed != "":
		o.test, o.testFrom = typed, "your answer"
	case command != "":
		o.test, o.testFrom = command, from
	}

	if len(o.repos) == 0 {
		if o.repos, err = g.askRepos(dir); err != nil {
			return o, err
		}
	}

	if o.platform == platformGithub {
		o.autoMerge, err = g.confirm("Merge the pull requests of two-way doors by itself (auto-merge)?", false)
	}
	return o, err
}

// initGuide is `berimbau init` asking.
func initGuide(ctx context.Context, dir string, o initOptions, g guide, newRepo NewRepo) error {
	stdout := g.out
	origin, err := initPreflight(ctx, dir, newRepo)
	if err != nil {
		return err
	}
	o.base = origin.Base
	repo, ok := newRepo(dir).(flow.Publisher)
	if !ok {
		return errors.New("this repository cannot commit: run init with flags")
	}
	// Before init writes to it: what the person changed there goes into the commit too.
	ignoreEdits, err := repo.Changes(ctx, ".gitignore")
	if err != nil {
		return err
	}
	if o, err = g.questions(ctx, dir, origin.URL, o); err != nil {
		return err
	}
	fmt.Fprintln(stdout)
	o, gitignore, err := writeBoard(ctx, dir, origin.URL, o, stdout, g.notifier)
	if err != nil {
		return err
	}

	changes, err := repo.Changes(ctx, ".berimbau", ".gitignore")
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\n%s\nfiles to commit:\n", gitignore)
	for _, line := range changes {
		fmt.Fprintf(stdout, "  %s\n", line[min(3, len(line)):])
	}
	if len(ignoreEdits) > 0 {
		fmt.Fprintln(stdout, ".gitignore had uncommitted changes before init: they are included.")
	}
	commit, err := g.confirm("Commit these?", true)
	if err != nil {
		fmt.Fprint(stdout, nextSteps(o, gitignore))
		return err
	}
	if !commit {
		fmt.Fprint(stdout, nextSteps(o, gitignore))
		return nil
	}
	upstream, err := newRepo(dir).UpstreamName(ctx)
	if err != nil {
		return err
	}
	if err := repo.Commit(ctx, boardCommitMessage, ".berimbau", ".gitignore"); err != nil {
		fmt.Fprintln(stdout, "\nthe board is written but not committed. What is left:\n"+
			`  git add .berimbau .gitignore && git commit -m "`+boardCommitMessage+`"`)
		if upstream != "" {
			fmt.Fprintln(stdout, "  git push")
		}
		fmt.Fprintln(stdout, "  berimbau update --yes")
		return err
	}
	fmt.Fprintf(stdout, "committed: %s\n", boardCommitMessage)

	// update reads the upstream's flow: a commit that is not pushed is invisible to it.
	pushed := true
	if upstream != "" {
		if pushed, err = g.confirm("Push to "+upstream+"?", true); err != nil {
			printUnpushed(stdout)
			return err
		}
		if pushed {
			if err := repo.Push(ctx); err != nil {
				fmt.Fprintf(stdout, "the push failed: %v\n", err)
				pushed = false
			}
		}
		if !pushed {
			printUnpushed(stdout)
		}
	} else if o.platform == platformGithub {
		fmt.Fprintf(stdout, "the branch has no upstream: push the board, each card starts from origin/%s\n", o.base)
	}

	if pushed {
		if err := guideUpdate(ctx, stdout, newRepo); err != nil {
			return err
		}
	}
	if err := g.service(ctx); err != nil {
		return err
	}
	if pushed {
		if err := g.trial(ctx, newRepo); err != nil {
			return err
		}
	}
	fmt.Fprint(stdout, "\ndaily use:\n"+
		"  berimbau add \"<title>\"            create a card and run it from this checkout\n"+
		"  berimbau status                   where each card is\n"+
		"  berimbau inbox                    what waits for you\n"+
		"  berimbau ok <card>                pass a gate, or answer a card that asks\n"+
		"  berimbau back <card> \"<reason>\"   send a card back\n")
	return nil
}

func printUnpushed(stdout io.Writer) {
	fmt.Fprint(stdout, "the board is committed but not pushed, and berimbau update cannot see it until it is:\n"+
		"  git push\n  berimbau update --yes\n")
}

// guideUpdate runs `update --yes`. It prints only the line that names the active flow,
// or, when there is none or update failed, all that update said.
func guideUpdate(ctx context.Context, stdout io.Writer, newRepo NewRepo) error {
	var out, warnings bytes.Buffer
	err := func() error {
		e, boardErr, err := open(newRepo)
		if err == nil {
			err = boardErr
		}
		if err != nil {
			return err
		}
		report, err := commands["update"].run(ctx, e, call{yes: true, out: &out})
		if err == nil {
			err = render(&out, report, false)
		}
		notifyPass(ctx, &warnings, "update", e)
		return err
	}()
	if err == nil {
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(line, "flow ") && strings.Contains(line, " is active") {
				fmt.Fprintln(stdout, line)
				return nil
			}
		}
	}
	stdout.Write(out.Bytes())
	stdout.Write(warnings.Bytes())
	if err != nil {
		return fmt.Errorf("update: %w\nthe board is committed but not active; try again: berimbau update --yes", err)
	}
	return nil
}

// service offers the unit that runs serve, and says when it would not survive a reboot.
// Only an end of input is an error: a setup without the service still works.
func (g guide) service(ctx context.Context) error {
	const byHand = "run `berimbau serve` in a terminal to keep cards moving"
	if goos != "linux" {
		fmt.Fprintf(g.out, "\nthere is no service for this system yet: %s\n", byHand)
		return nil
	}
	active := func() bool {
		state, err := systemd.Active(ctx, systemd.UnitName)
		return err == nil && state == "active"
	}
	installed, err := systemd.Installed(systemd.UnitName)
	if err != nil {
		fmt.Fprintf(g.out, "%v\n%s\n", err, byHand)
		return nil
	}
	if !installed || !active() {
		fmt.Fprintln(g.out)
		install, err := g.confirm("Install the service that keeps cards moving (a systemd user unit)?", true)
		if err != nil {
			return err
		}
		if !install {
			fmt.Fprintf(g.out, "no service: %s\n", byHand)
			return nil
		}
		if err := serviceInstall(ctx, g.out); err != nil {
			fmt.Fprintf(g.out, "the service was not installed: %v\n%s\n", err, byHand)
			return nil
		}
	} else {
		fmt.Fprintln(g.out, "\nthe service is already installed and active")
	}
	if !active() {
		fmt.Fprintf(g.out, "the service is not active: %s\n", byHand)
		return nil
	}
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	switch on, err := systemd.Linger(ctx, name); {
	case err != nil:
		fmt.Fprintf(g.out, "could not check whether lingering is on (%v). Without it the service does not survive\n"+
			"a reboot or a WSL restart; to turn it on:\n  sudo loginctl enable-linger %s\n", err, name)
	case !on:
		fmt.Fprintf(g.out, "lingering is off: the service will not survive a reboot or a WSL restart. To turn it on:\n"+
			"  sudo loginctl enable-linger %s\n", name)
	}
	return nil
}

// trialSkip is why no trial card runs with the config.toml at path, or "": the trial of
// a board whose store is shared would put its events there.
func trialSkip(path string) string {
	var have struct {
		Store struct {
			Kind string `toml:"kind"`
		} `toml:"store"`
	}
	// A config that is not there, or does not load, names no shared store.
	if _, err := toml.DecodeFile(path, &have); err != nil || have.Store.Kind == "" || have.Store.Kind == "file" {
		return ""
	}
	return fmt.Sprintf("%s has a [store] of kind %q, which other people or machines may share", path, have.Store.Kind)
}

// trial offers one card through a board that costs nothing. A failure is printed and
// the setup goes on; only an end of input is an error.
func (g guide) trial(ctx context.Context, newRepo NewRepo) error {
	path, err := config.DefaultPath()
	if err != nil {
		return nil // no home directory: every command says so
	}
	fmt.Fprintln(g.out)
	if why := trialSkip(path); why != "" {
		fmt.Fprintf(g.out, "no trial card: %s\n", why)
		return nil
	}
	run, err := g.confirm("Run a trial card (no tokens)?", true)
	if err != nil || !run {
		return err
	}
	if err := runTrial(ctx, g.out, newRepo); err != nil {
		fmt.Fprintf(g.out, "the trial card failed: %v\nthe board of this project is set up all the same\n", err)
	}
	return nil
}

// runTrial takes a card to done on a board of its own: a throwaway repository, runner
// none, with its own HOME and config.toml. Nothing of the person's is read or written:
// no card, no registry entry, no notifier, no worktree.
func runTrial(ctx context.Context, stdout io.Writer, newRepo NewRepo) (err error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt) // Ctrl-C still removes the directory
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "berimbau-trial-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, removeTree(tmp)) }()

	dir, home := filepath.Join(tmp, "berimbau-trial"), filepath.Join(tmp, "home")
	configPath := filepath.Join(tmp, "config.toml")
	files, err := initPlan(initOptions{platform: platformLocal, runner: "none", base: "main"})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	if err := writeInitFiles(dir, files); err != nil {
		return err
	}
	if _, err := ignoreLocalData(filepath.Join(dir, ".gitignore")); err != nil {
		return err
	}
	if err := os.WriteFile(configPath, []byte("identity = \""+config.LocalIdentity("trial")+"\"\n"), 0o644); err != nil {
		return err
	}
	repo, ok := newRepo(dir).(flow.Publisher)
	if !ok {
		return errors.New("this repository cannot be created")
	}
	if err := repo.Create(ctx, boardCommitMessage); err != nil {
		return err
	}

	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "BERIMBAU_") || strings.HasPrefix(kv, "GIT_")
	})
	env = append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"), "BERIMBAU_CONFIG="+configPath)
	fmt.Fprintf(stdout, "trial card in %s, removed afterwards\n", dir)
	for _, step := range []struct {
		show bool
		args []string
	}{
		{false, []string{"update", "--yes"}},
		{true, []string{"add", "trial card"}},
		{true, []string{"tick", "--watch", "--interval", "1s"}},
		{true, []string{"status", "--done"}},
	} {
		cmd := exec.CommandContext(ctx, exe, step.args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if step.show || err != nil {
			fmt.Fprintf(stdout, "$ berimbau %s\n%s", strings.Join(step.args, " "), out)
		}
		if err != nil {
			return fmt.Errorf("berimbau %s: %w", strings.Join(step.args, " "), errors.Join(err, ctx.Err()))
		}
	}
	return nil
}

// removeTree removes dir, again if a run that is still ending wrote while it went.
func removeTree(dir string) (err error) {
	for range 20 {
		if err = os.RemoveAll(dir); err == nil {
			if _, serr := os.Stat(dir); errors.Is(serr, fs.ErrNotExist) {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("could not remove %s: %w", dir, err)
}

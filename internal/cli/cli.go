// Package cli is the berimbau command line: argument parsing, wiring the engine to the
// project, and text or JSON output.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"berimbau/internal/board"
	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/flow"
	"berimbau/internal/graph"
	"berimbau/internal/ids"
	"berimbau/internal/machine"
	"berimbau/internal/report"
	"berimbau/internal/spantrace"
	"berimbau/internal/state"
	"berimbau/internal/store"
	"berimbau/internal/store/aimemory"
	"berimbau/internal/store/filestore"
	"berimbau/internal/store/sqlitestore"
	"berimbau/internal/supervise"
	"berimbau/internal/upgrade"
)

// commandList is the usage lines, shared by the usage error and the help overview.
const commandList = `start and keep a board:
  berimbau backup <file> [--json]
  berimbau boards [pause|resume|remove <board>] [add [<path>]] [scan [<dir>]] [--json]
  berimbau copy-store <config.toml> [--json]
  berimbau init [--platform local|github] [--runner claude|none] [--test <cmd>]
                [--evidence <cmd> --evidence-paths <paths>] [--auto-merge]
  berimbau notify-desktop
  berimbau restore <file> [--json]
  berimbau serve [--interval <duration>] [--once]
  berimbau service install|uninstall|status [--json]
  berimbau uninstall [--yes]
  berimbau update [--yes] [--json]
  berimbau upgrade [--from <checkout>]
  berimbau version [--json]
move cards:
  berimbau add <words> [--no-take] [--json]
  berimbau allow <card> <path>... [--json]
  berimbau assign <card> <github:login|none> [--step] [--json]
  berimbau back [<card>] <reason> [--to <step>] [--json]
  berimbau cancel <card> [<reason>] [--json]
  berimbau move <card> <step> [<reason>] [--json]
  berimbau ok [<card>] [<note>] [--json]
  berimbau steer [<card>] <message> [--json]
  berimbau stop <card> [<reason>] [--json]
  berimbau take <card> [--json]
see:
  berimbau
  berimbau card <card> [--json]
  berimbau flow --json
  berimbau graph [--card <card>] [--format mermaid|dot|text]
  berimbau inbox [-i] [--all] [--json]
  berimbau lessons [--since <duration>] [--json]
  berimbau report <card> [--pr-body]
  berimbau stats [--since <duration>] [--json]
  berimbau status [--mine] [--done] [--closed] [--all] [--json]
run by hand:
  berimbau tick [--json]
help:
  berimbau help [<topic>|<command>|search <words> [--all] [--json]]
`

const usage = `berimbau sets the rhythm of a board of cards.

usage:
` + commandList + `
<card> is a card id or a unique prefix of one. Run berimbau inside a project: a
directory that holds .berimbau/board.toml, or one below it.

with no arguments, a terminal opens the panel of every registered board: what waits
for you first, then each board's other cards (o ok, b back, a add, p PR, enter
opens a card, q quit); elsewhere it prints every board's status and exits 0.
take says this checkout runs the card; tick runs only the cards taken here.
add creates a card from the words (the first line is the title, the rest the body)
and takes it here. ok passes the gate a card waits at, or answers an agent that
ended with needs_human (the step goes on into its exit checks); with no card it
takes the one that waits for you. back sends a card back, its own step by
default, with the reason as the agent's feedback, whether it is running, idle,
interrupted, waiting, failed or done; a running agent is stopped and starts
again. back may leave the card out when exactly one card waits for you.
Only the card's owner decides its gates: the card owner,
else the step's assignee, else the step's owner.
report prints the card's merge-decision record from its events alone; it reads
the store and nothing else, writes nothing and may run inside an agent.
stats counts, for every registered board, what happened in a window (default 7
days): cards created, done, cancelled, runs, people stepping in, and reverts of
auto-merges on main. It writes nothing.
lessons reads the reasons people gave in a window (back, move, stop, cancel and
the answers to an agent's needs_human) on every registered board, groups the ones
that say the same, and shows how often each happened and whether a check already
quotes it. A group that repeats with no check is the next check to write. It
writes nothing.
update brings .berimbau/ and the board's active flow to the upstream's.
inbox lists what waits for you: gates you decide, cards assigned to you, your
cards that are held, failed or stopped, cards nobody has taken, and cards taken
here that this checkout holds back. status --mine lists the cards taken here.
inbox -i lists the same on a terminal and acts on an item with one key.

tick and every command that writes end with a pass of your [[notifier]]s, which
get each new event about you once.

tick launches agents and checks that keep running after it returns; run it again,
by hand or from a timer, to see them through.

exit codes: 0 ok, 1 usage or validation error (for tick: a card failed), 3 store
unavailable

berimbau help explains the topics (setup, start, flow, cards, agents, config,
plugins) and every command; berimbau <command> --help shows one command.
`

const (
	exitOK          = 0
	exitInvalid     = 1
	exitUnavailable = 3
)

// NewRepo opens the git checkout that holds a project's .berimbau/.
type NewRepo func(root string) flow.Repo

type command struct {
	args   string // positional arguments, for the usage error
	min    int    // fewest positional arguments
	max    int    // most, or -1 for no limit
	flags  string // what it takes besides --json: no-take, yes, to, step, mine, done, closed, all, interactive
	board  bool   // needs board.toml; the others run, with a warning, when it does not load
	people bool   // a person's command: refused inside an agent or a check
	writes bool   // writes events, so a notifier pass follows it
	run    func(ctx context.Context, e *engine.Engine, a call) (any, error)
}

// call is one command's parsed arguments and its terminal.
type call struct {
	pos                     []string
	to, runner              string
	platform, test          string   // init's
	repos, repoTests        []string // add's one --repo; init's pairs
	evidence                string
	evidencePaths           string
	autoMerge               bool
	noTake, yes, step, mine bool
	key, answeredBy         string // add's --key; ok's and back's --answered-by
	keySet, answeredBySet   bool   // an empty value given is an error, not no value
	all                     bool   // every registered board (status, inbox)
	done                    bool   // status: the cards finished in the last day too
	closed                  bool   // status: every done and cancelled card too
	watch, forever          bool
	once                    bool          // serve's: one pass, then exit
	from                    string        // upgrade's
	interval                time.Duration // --watch's pause between ticks; 0 until --interval sets it
	intervalSet             bool
	since                   time.Duration // stats' window; 0 until --since sets it
	sinceSet                bool
	card, format            string // graph's
	cardSet                 bool
	interactive             bool
	depth                   int // boards scan's
	json                    bool
	prBody                  bool // report: fit a pull request body
	in                      io.Reader
	out                     io.Writer // where update shows its diff and asks; stderr with --json
}

var commands = map[string]command{
	"add": {"<words> [--key <key>]", 1, -1, "no-take repo key", true, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		title, body, _ := strings.Cut(strings.Join(a.pos, " "), "\n")
		title, body = strings.TrimSpace(title), strings.TrimSpace(body)
		if title == "" {
			return nil, errors.New("the title is empty: the first line of the words is the title")
		}
		switch active, err := e.HasActiveFlow(ctx); {
		case err != nil:
			return nil, err
		case !active:
			return nil, errors.New("no active flow: run `berimbau update --yes` first (berimbau help flow)")
		}
		if len(a.repos) > 1 {
			return nil, errors.New("a card has one repository: give --repo once")
		}
		var (
			c       state.Card
			existed bool
			err     error
		)
		if a.keySet {
			c, existed, err = e.NewKeyed(ctx, title, body, strings.Join(a.repos, ""), a.key)
		} else {
			c, err = e.NewIn(ctx, title, body, strings.Join(a.repos, ""))
		}
		if err != nil {
			return c, err
		}
		// A card that was there is shown as it is: taking it is the first call's.
		if !a.noTake && !existed {
			return takeNew(ctx, e, c)
		}
		// The card is created either way, so a failed look only loses the note.
		if v, err := e.Card(ctx, c.ID); !existed && err == nil && v.AutoTakeable {
			return engine.Took{Card: c, Notes: []string{"auto-take is on here: the next tick takes it"}}, nil
		}
		return c, nil
	}},
	"ok": {"[<card>] [<note>] [--answered-by <name>]", 0, -1, "answered-by", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		if err := a.checkAnsweredBy(); err != nil {
			return nil, err
		}
		if len(a.pos) > 0 {
			return e.ApproveAnswered(ctx, a.pos[0], strings.Join(a.pos[1:], " "), a.answeredBy)
		}
		id, err := theOneWaiting(ctx, e)
		if err != nil {
			return nil, err
		}
		return e.ApproveAnswered(ctx, id, "", a.answeredBy)
	}},
	"take": {"<card>", 1, 1, "", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Take(ctx, a.pos[0])
	}},
	"back": {"[<card>] <why> [--to <step>] [--answered-by <who>]", 1, -1, "to answered-by", true, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		if err := a.checkAnsweredBy(); err != nil {
			return nil, err
		}
		// The first word is the card only when it names one and a reason follows.
		if len(a.pos) >= 2 && e.IsCard(ctx, a.pos[0]) {
			return e.BackAnswered(ctx, a.pos[0], strings.Join(a.pos[1:], " "), a.to, a.answeredBy)
		}
		// A card alone is not a reason for the one that waits.
		if len(a.pos) == 1 && e.IsCard(ctx, a.pos[0]) {
			return nil, errors.New(`a reason is required: berimbau back <card> "<reason>"`)
		}
		id, err := e.Waiting(ctx)
		if err != nil {
			return nil, err
		}
		return e.BackAnswered(ctx, id, strings.Join(a.pos, " "), a.to, a.answeredBy)
	}},
	"assign": {"<card> <github:login|none> [--step]", 2, 2, "step", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Assign(ctx, a.pos[0], a.pos[1], a.step)
	}},
	"move": {"<card> <step> [<reason>]", 2, -1, "", true, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Move(ctx, a.pos[0], a.pos[1], strings.Join(a.pos[2:], " "))
	}},
	"stop": {"<card> [<reason>]", 1, -1, "", false, false, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Stop(ctx, a.pos[0], strings.Join(a.pos[1:], " "))
	}},
	"allow": {"<card> <path>...", 2, -1, "", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Allow(ctx, a.pos[0], a.pos[1:])
	}},
	"steer": {"[<card>] <message>", 1, 2, "", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		if len(a.pos) == 2 {
			return e.Steer(ctx, a.pos[0], a.pos[1])
		}
		return e.Steer(ctx, "", a.pos[0])
	}},
	"cancel": {"<card> [<reason>]", 1, -1, "", false, false, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Cancel(ctx, a.pos[0], strings.Join(a.pos[1:], " "))
	}},
	"status": {"[--mine] [--done] [--closed] [--all]", 0, 0, "mine done closed all", false, false, false, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Overview(ctx, a.mine)
	}},
	"inbox": {"[-i] [--all]", 0, 0, "interactive all", false, false, false, func(ctx context.Context, e *engine.Engine, _ call) (any, error) {
		return inboxOf(ctx, e)
	}},
	"card": {"<card>", 1, 1, "", false, false, false, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Card(ctx, a.pos[0])
	}},
	"update": {"", 0, 0, "yes", false, true, true, func(ctx context.Context, e *engine.Engine, a call) (any, error) {
		return e.Update(ctx, a.confirm)
	}},
	"copy-store": {"<config.toml>", 1, 1, "", false, true, false, copyStore},
	"backup":     {"<file>", 1, 1, "", false, true, false, backupBoard},
	"restore":    {"<file>", 1, 1, "", false, true, false, restoreBoard},
}

// takeNew takes a card just created. The card exists either way, and the error says so.
func takeNew(ctx context.Context, e *engine.Engine, c state.Card) (any, error) {
	took, err := e.Take(ctx, c.ID)
	if err != nil {
		return nil, fmt.Errorf("card %s is created, but not taken: %w", c.ID, err)
	}
	return took, nil
}

// theOneWaiting is the card id ok approves when none is named: the only card in the
// inbox at a gate or held (what ok can pass).
func theOneWaiting(ctx context.Context, e *engine.Engine) (string, error) {
	items, err := e.Inbox(ctx)
	if err != nil {
		return "", err
	}
	var waiting []engine.InboxItem
	seen := map[string]bool{}
	for _, it := range items {
		if (it.Kind == "gate" || it.Kind == "held") && !seen[it.Card] {
			seen[it.Card] = true
			waiting = append(waiting, it)
		}
	}
	switch len(waiting) {
	case 0:
		return "", errors.New("nothing waits for you to approve")
	case 1:
		return waiting[0].Card, nil
	}
	var b strings.Builder
	b.WriteString("several cards wait for you:\n")
	for _, it := range waiting {
		fmt.Fprintf(&b, "%s  %s  (%s, step %s)\n", it.Card, it.Title, it.Kind, it.Step)
	}
	b.WriteString("name one: berimbau ok <card>")
	return "", errors.New(b.String())
}

// removed are command names that no longer exist, by the name that replaced each. It only
// words the unknown-command error.
var removed = map[string]string{"new": "add", "approve": "ok", "reject": "back"}

// removedName is the error for a removed command name, or "" for any other word.
func removedName(name string) string {
	if now, ok := removed[name]; ok {
		return fmt.Sprintf("unknown command %q: use %q", name, "berimbau "+now)
	}
	return ""
}

// ownCommands are the commands that do not run on an opened engine as commands do:
// each reads its own arguments.
var ownCommands = map[string]ownCommand{
	"help": noStdin(func(_ context.Context, args []string, stdout, stderr io.Writer, _ NewRepo) int {
		return help(args, stdout, stderr)
	}),
	"init":           initCmd,
	"notify-desktop": notifyDesktop,
	"tick":           noStdin(tick),
	"report":         noStdin(printReport),
	"stats":          noStdin(statsCmd),
	"lessons":        noStdin(lessonsCmd),
	"flow":           noStdin(printFlow),
	"version":        noStdin(printVersion),
	"upgrade":        noStdin(upgradeCmd),
	"uninstall":      uninstallCmd,
	"serve":          noStdin(serveCmd),
	"service":        noStdin(serviceCmd),
	"graph":          noStdin(printGraph),
	"boards":         boardsCmd,
}

// ownSpecs is what each of ownCommands takes, for parse; help reads its own arguments.
var ownSpecs = map[string]command{
	"init":           {max: 0, flags: "runner platform test evidence evidence-paths repo repo-test auto-merge"},
	"notify-desktop": {max: 0},
	"tick":           {max: 0, flags: "watch interval forever"},
	"report":         {min: 1, max: 1, flags: "pr-body"},
	"stats":          {max: 0, flags: "since"},
	"lessons":        {max: 0, flags: "since"},
	"flow":           {},
	"version":        {max: 0},
	"upgrade":        {max: 0, flags: "from"},
	"uninstall":      {max: 0, flags: "yes"},
	"serve":          {max: 0, flags: "interval once"},
	"service":        {min: 1, max: 1},
	"graph":          {flags: "card format"},
	"boards":         {max: 2},
}

// ownCommand takes the command's span context first, so what it opens and runs is a
// child of the command in a trace.
type ownCommand func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int

// noStdin is run as an ownCommand that reads no input.
func noStdin(run func(ctx context.Context, args []string, stdout, stderr io.Writer, newRepo NewRepo) int) ownCommand {
	return func(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
		return run(ctx, args, stdout, stderr, newRepo)
	}
}

// confirm shows the update about to happen and asks for it, unless --yes. With no
// terminal to ask on, it refuses.
func (a call) confirm(r engine.UpdateReport) (bool, error) {
	fmt.Fprint(a.out, r.Diff)
	if r.Plan.Reason != "" {
		fmt.Fprintln(a.out, r.Plan.Reason)
	}
	fmt.Fprintln(a.out, verdict(r))
	for _, line := range r.Leaves {
		fmt.Fprintln(a.out, line)
	}
	if a.yes {
		return true, nil
	}
	if !isTerminal(a.in) {
		return false, errors.New("update changes the flow every checkout runs: confirm it from a terminal, or pass --yes")
	}
	fmt.Fprintf(a.out, "%s flow %s? [y/N] ", r.Plan.Action, flow.Short(r.Plan.To))
	line, _ := bufio.NewReader(a.in).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

func verdict(r engine.UpdateReport) string {
	switch {
	case r.MinEngine == "":
		return "min_engine: none"
	case r.TooOld:
		return fmt.Sprintf("board needs engine ≥ %s: install a newer berimbau: `%s` (this engine is %s)", r.MinEngine, upgradeCommand(), engine.Version)
	}
	return fmt.Sprintf("min_engine %s: this engine (%s) meets it", r.MinEngine, engine.Version)
}

// isTerminal reports whether stream, a reader or a writer, is a terminal.
func isTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok {
		return false
	}
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}

// Main runs one command and returns the process exit code. newRepo opens the
// project's git checkout.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	ctx, span := spantrace.Start(context.Background(), spantrace.Command)
	defer spantrace.Flush()
	defer span.End()
	return mainRun(ctx, args, stdin, stdout, stderr, newRepo)
}

// mainRun is Main inside the command's span: ctx carries it to the engine.
func mainRun(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	if len(args) == 0 {
		return bare(ctx, stdin, stdout, stderr, newRepo)
	}
	args, notice, err := redirect(deprecations, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau: %v\n", err)
		return exitInvalid
	}
	if notice != "" {
		fmt.Fprintf(stderr, "berimbau: %s\n", strings.ReplaceAll(notice, "\n", "\nberimbau: "))
	}
	name := args[0]
	if isHelpFlag(args[1:]) && helpText("cmd-"+name) != "" {
		fmt.Fprint(stdout, helpText("cmd-"+name))
		return exitOK
	}
	switch name {
	case "-h", "--help":
		return help(nil, stdout, stderr)
	case "__run":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: berimbau __run <run dir>")
			return exitInvalid
		}
		return supervise.Main(args[1])
	case "__update-check":
		updateCheck(ctx)
		return exitOK
	}
	if run, ok := ownCommands[name]; ok {
		return run(ctx, args[1:], stdin, stdout, stderr, newRepo)
	}
	cmd, ok := commands[name]
	if !ok {
		why := removedName(name)
		if why == "" {
			why = fmt.Sprintf("unknown command %q", name)
		}
		fmt.Fprintf(stderr, "berimbau: %s\n\n%s", why, usage)
		return exitInvalid
	}
	a, err := parse(name, cmd, args[1:])
	if err != nil {
		fmt.Fprintf(stderr, "berimbau %s: %v\nusage: berimbau %s %s\n", name, err, name, cmd.args)
		return exitInvalid
	}
	if a.all && a.interactive {
		fmt.Fprintf(stderr, "berimbau %s: --all has no interactive form yet\nusage: berimbau %s %s\n", name, name, cmd.args)
		return exitInvalid
	}
	if a.all {
		code := allBoards(ctx, name, a, stdout, stderr, newRepo)
		if code == exitOK {
			notifyUpdate(stdout, stderr, name, a)
		}
		return code
	}
	if a.interactive {
		return interactiveInbox(ctx, a, stdin, stdout, stderr, newRepo)
	}
	a.in, a.out = stdin, stdout
	if a.json {
		a.out = stderr
	}
	// This stops accidents only. An agent gets the config path (BERIMBAU_CONFIG), and
	// isolated_home moves HOME without hiding files, so an agent that unsets the variable
	// can act as the person: the config holds the identity and, for ai-memory, names the
	// key file.
	// `add --no-take` gives no consent, so an agent or a check may create a card with it.
	if cmd.people && !a.noTake && os.Getenv("BERIMBAU_CONTRACT") != "" {
		return exitCode(stderr, name, errors.New("people commands cannot run inside an agent or a check"))
	}
	e, boardErr, err := open(newRepo)
	if err == nil && boardErr != nil {
		if cmd.board {
			err = boardErr
		} else if name != "status" { // status says it after the list
			fmt.Fprintf(stderr, "berimbau %s: warning: no card advances until the board loads: %v\n", name, boardErr)
		}
	}
	if err == nil {
		var out any
		if out, err = cmd.run(ctx, e, a); err == nil {
			err = showStatus(stdout, out, a)
		}
		if err == nil && name == "status" && boardErr != nil {
			// On stderr with --json, which keeps stdout one document.
			w := stdout
			if a.json {
				w = stderr
			}
			fmt.Fprintf(w, "berimbau status: warning: the board does not load, so no card advances: %v\n", boardErr)
		}
		if cmd.writes {
			notifyPass(ctx, stderr, name, e)
		}
		if err == nil {
			notifyUpdate(stdout, stderr, name, a)
		}
	}
	return exitCode(stderr, name, err)
}

// notifyPass runs the notifier pass that ends every writing command and tick. Its
// failures are warnings: they never change the exit code.
func notifyPass(ctx context.Context, stderr io.Writer, name string, e *engine.Engine) {
	warnings, err := e.Notify(ctx)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("notifier pass: %v", err))
	}
	for _, w := range warnings {
		fmt.Fprintf(stderr, "berimbau %s: warning: %s\n", name, w)
	}
}

// tick runs one tick, or with --watch keeps running ticks (see watch.go).
func tick(ctx context.Context, args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("tick", ownSpecs["tick"], args)
	if err == nil {
		err = a.watchFlags()
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau tick: %v\nusage: berimbau tick [--watch [--interval <duration>] [--forever]] [--json]\n", err)
		return exitInvalid
	}
	if a.watch {
		return watch(ctx, a, stdout, stderr, newRepo)
	}
	return tickOnce(ctx, a.json, false, false, stdout, stderr, newRepo).code
}

// tickPass is what one tick, or one idle poll, saw, for the caller that goes on.
type tickPass struct {
	code  int    // the exit code of this tick
	quiet bool   // it acted on nothing, warned of nothing and held nothing back
	live  bool   // a card taken here still waits on the engine, not on a person, or a turn was cut short (only with wantLive)
	seen  string // the board's fingerprint (only with wantLive); empty after a busy tick, which matches no board
}

// look reads the board once. live says a card taken here, or one auto_take would take,
// waits on the engine; with
// forever a run still going here counts too, so that a held card is still collected,
// timed out or killed. seen fingerprints every card's id and last record, and is not
// empty even for a board with no cards.
func look(ctx context.Context, e *engine.Engine, forever bool) (live bool, seen string, err error) {
	views, err := e.Status(ctx)
	if err != nil {
		return false, "", err
	}
	var b strings.Builder
	b.WriteString("board\n")
	for _, v := range views {
		fmt.Fprintf(&b, "%s %s\n", v.Card.ID, v.Card.Head)
		live = live || v.Mine && waitsOnEngine(v) || v.AutoTakeable || forever && v.RunsHere
	}
	return live, b.String(), nil
}

// pollOnce is the idle watch's look at the project: no tick, no notifier pass, no
// lock and no event written.
func pollOnce(ctx context.Context, newRepo NewRepo, stderr io.Writer) tickPass {
	ctx, sp := spantrace.Start(ctx, spantrace.Poll)
	defer spantrace.Flush()
	defer sp.End()
	e, boardErr, err := open(newRepo)
	if err == nil {
		err = boardErr
	}
	var p tickPass
	if err == nil {
		p.live, p.seen, err = look(ctx, e, true)
	}
	p.code = exitCode(stderr, "tick", err)
	return p
}

// tickOnce runs one tick against the project as it is now and reports each card it
// failed on. With wantLive, which is how a watch calls it, it also looks at the board
// afterwards (see look); without it, it warns of a card whose turn was cut short, since
// only a watch is sure to run the next tick.
func tickOnce(ctx context.Context, asJSON, wantLive, forever bool, stdout, stderr io.Writer, newRepo NewRepo) tickPass {
	ctx, sp := spantrace.Start(ctx, spantrace.Tick)
	defer spantrace.Flush() // after the span ends: defers run last in, first out
	defer sp.End()
	e, boardErr, err := open(newRepo)
	if err == nil {
		err = boardErr
	}
	if err != nil {
		return tickPass{code: exitCode(stderr, "tick", err)}
	}
	res, err := e.Tick(ctx)
	if err == nil {
		for i := range res.Cards {
			if c := &res.Cards[i]; c.CutShort && !wantLive {
				c.Warnings = append(c.Warnings, fmt.Sprintf("stopped after %d acts; the next tick goes on", engine.MaxActs))
			}
		}
		err = render(stdout, res, asJSON)
	}
	notifyPass(ctx, stderr, "tick", e)
	if err != nil {
		return tickPass{code: exitCode(stderr, "tick", err)}
	}
	p := tickPass{quiet: !res.Busy && len(res.Cards) == 0 && len(res.Warnings) == 0}
	for _, w := range res.Warnings {
		fmt.Fprintf(stderr, "berimbau tick: warning: %s\n", w)
	}
	for _, c := range res.Cards {
		if c.Err != nil {
			fmt.Fprintf(stderr, "berimbau tick: card %s: %v\n", c.Card, c.Err)
			p.code = exitInvalid
		}
	}
	if wantLive && p.code == exitOK {
		p.live, p.seen, err = look(ctx, e, forever)
		if err != nil {
			return tickPass{code: exitCode(stderr, "tick", err)}
		}
		// A turn cut short has work left whatever its card's status says: a card that is done
		// may still have its workspace to release.
		p.live = p.live || slices.ContainsFunc(res.Cards, func(c engine.CardTick) bool { return c.CutShort })
		if res.Busy {
			p.seen = ""
		}
	}
	return p
}

// printReport writes a card's report. It takes no lock, writes nothing, and reads
// neither the board nor the runs directory, so it also skips the page cache there.
func printReport(ctx context.Context, args []string, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("report", ownSpecs["report"], args)
	if err == nil && a.json {
		err = errors.New("report has no --json")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau report: %v\nusage: berimbau report <card> [--pr-body]\n", err)
		return exitInvalid
	}
	err = func() error {
		root, err := jobProjectRoot() // agents run it in the card's workspace
		if err != nil {
			return err
		}
		configPath, err := boardConfig(root)
		if err != nil {
			return err
		}
		_, pages, err := openStore(root, configPath, true)
		if err != nil {
			return err
		}
		l := &eventlog.Log{Pages: pages}
		id, err := l.Resolve(ctx, a.pos[0])
		if err != nil {
			return err
		}
		h, err := l.Load(ctx, id)
		if err != nil {
			return err
		}
		rep := report.Build(h)
		var out []byte
		if a.prBody {
			out = rep.Fit(report.GitHubBodyMax)
		} else {
			out = rep.Markdown()
		}
		_, err = stdout.Write(out)
		return err
	}()
	return exitCode(stderr, "report", err)
}

// printFlow writes the loaded board's flow map. It reads board.toml and the
// checkout's git state and nothing else: no config.toml, no store, no lock.
func printFlow(ctx context.Context, args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("flow", ownSpecs["flow"], args)
	if err == nil && !a.json {
		err = errors.New("--json is required: flow has no text output")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau flow: %v\nusage: berimbau flow --json\n", err)
		return exitInvalid
	}
	err = func() error {
		root, err := projectRoot()
		if err != nil {
			return err
		}
		b, err := board.Load(root)
		if err != nil {
			return err
		}
		local, err := newRepo(root).Local(ctx)
		if err != nil {
			return err
		}
		return render(stdout, engine.Map(b, local), true)
	}()
	return exitCode(stderr, "flow", err)
}

// graphFormats are the drawings `graph --format` names.
var graphFormats = map[string]func(*board.Board, *graph.Trail) []byte{
	"mermaid": graph.Mermaid, "dot": graph.Dot, "text": graph.Text,
}

// printGraph draws the loaded board, with --card the card's trail on it. It takes no
// lock and writes nothing; without --card it reads board.toml alone, and with it the
// store as report does, skipping the page cache.
func printGraph(ctx context.Context, args []string, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("graph", ownSpecs["graph"], args)
	switch {
	case err != nil:
	case a.json:
		err = errors.New("graph has no --json: the flow as data is `berimbau flow --json`")
	case a.cardSet && a.card == "":
		err = errors.New("--card needs a card id")
	case graphFormats[a.format] == nil:
		err = fmt.Errorf("unknown format %q", a.format)
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau graph: %v\nusage: berimbau graph [--card <card>] [--format mermaid|dot|text]\n", err)
		return exitInvalid
	}
	err = func() error {
		root, err := projectRoot()
		if err != nil {
			return err
		}
		b, err := board.Load(root)
		if err != nil {
			return err
		}
		var trail *graph.Trail
		if a.cardSet {
			configPath, err := boardConfig(root)
			if err != nil {
				return err
			}
			_, pages, err := openStore(root, configPath, true)
			if err != nil {
				return err
			}
			l := &eventlog.Log{Pages: pages}
			id, err := l.Resolve(ctx, a.card)
			if err != nil {
				return err
			}
			h, err := l.Load(ctx, id)
			if err != nil {
				return err
			}
			t := graph.Follow(h)
			trail = &t
		}
		_, err = stdout.Write(graphFormats[a.format](b, trail))
		return err
	}()
	return exitCode(stderr, "graph", err)
}

func exitCode(stderr io.Writer, name string, err error) int {
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, store.ErrUnavailable):
		fmt.Fprintf(stderr, "berimbau %s: %v\n", name, err)
		return exitUnavailable
	}
	fmt.Fprintf(stderr, "berimbau %s: %v\n", name, err)
	return exitInvalid
}

// flagDefs is every flag a command can take, by the name command.flags uses; json is
// every command's. A new flag goes here, so the vocabulary test sees it.
var flagDefs = map[string]func(*flag.FlagSet, *call){
	"json":    func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.json, "json", false, "") },
	"no-take": func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.noTake, "no-take", false, "") },
	"yes":     func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.yes, "yes", false, "") },
	"to":      func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.to, "to", "", "") },
	"step":    func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.step, "step", false, "") },
	"key": func(fs *flag.FlagSet, a *call) {
		fs.Func("key", "", func(v string) error {
			if a.keySet {
				return errors.New("a card has one key: give --key once")
			}
			a.key, a.keySet = v, true
			return nil
		})
	},
	"answered-by": func(fs *flag.FlagSet, a *call) {
		fs.Func("answered-by", "", func(v string) error {
			a.answeredBy, a.answeredBySet = v, true
			return nil
		})
	},
	"pr-body": func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.prBody, "pr-body", false, "") },
	"mine":    func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.mine, "mine", false, "") },
	"done":    func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.done, "done", false, "") },
	"all":     func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.all, "all", false, "") },
	"closed":  func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.closed, "closed", false, "") },
	"watch":   func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.watch, "watch", false, "") },
	"interactive": func(fs *flag.FlagSet, a *call) {
		fs.BoolVar(&a.interactive, "i", false, "")
		fs.BoolVar(&a.interactive, "interactive", false, "")
	},
	"forever": func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.forever, "forever", false, "") },
	"once":    func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.once, "once", false, "") },
	"interval": func(fs *flag.FlagSet, a *call) {
		fs.Func("interval", "", func(v string) (err error) {
			a.interval, err = time.ParseDuration(v)
			a.intervalSet = true
			return err
		})
	},
	"runner":         func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.runner, "runner", "claude", "") },
	"platform":       func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.platform, "platform", "", "") },
	"test":           func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.test, "test", "", "") },
	"evidence":       func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.evidence, "evidence", "", "") },
	"evidence-paths": func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.evidencePaths, "evidence-paths", "", "") },
	"auto-merge":     func(fs *flag.FlagSet, a *call) { fs.BoolVar(&a.autoMerge, "auto-merge", false, "") },
	"repo": func(fs *flag.FlagSet, a *call) {
		fs.Func("repo", "", func(v string) error { a.repos = append(a.repos, v); return nil })
	},
	"repo-test": func(fs *flag.FlagSet, a *call) {
		fs.Func("repo-test", "", func(v string) error { a.repoTests = append(a.repoTests, v); return nil })
	},
	"card": func(fs *flag.FlagSet, a *call) {
		fs.Func("card", "", func(v string) error {
			a.card, a.cardSet = v, true
			return nil
		})
	},
	"since": func(fs *flag.FlagSet, a *call) {
		fs.Func("since", "", func(v string) (err error) {
			a.since, err = parseSince(v)
			a.sinceSet = true
			return err
		})
	},
	"from":   func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.from, "from", "", "") },
	"depth":  func(fs *flag.FlagSet, a *call) { fs.IntVar(&a.depth, "depth", 3, "") },
	"format": func(fs *flag.FlagSet, a *call) { fs.StringVar(&a.format, "format", "mermaid", "") },
}

// checkAnsweredBy refuses `--answered-by ""`: the engine reads "" as no outside name.
func (a call) checkAnsweredBy() error {
	if a.answeredBySet && a.answeredBy == "" {
		return errors.New("answered-by is blank")
	}
	return nil
}

// parse reads flags anywhere among the positional arguments; "--" ends the flags.
func parse(name string, cmd command, args []string) (a call, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, f := range append(strings.Fields(cmd.flags), "json") {
		flagDefs[f](fs, &a)
	}
	for {
		if err := fs.Parse(args); err != nil {
			return call{}, err
		}
		rest := fs.Args()
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			a.pos = append(a.pos, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		a.pos, args = append(a.pos, rest[0]), rest[1:]
	}
	switch {
	case len(a.pos) < cmd.min:
		return call{}, fmt.Errorf("missing arguments")
	case cmd.max >= 0 && len(a.pos) > cmd.max:
		return call{}, fmt.Errorf("too many arguments")
	}
	return a, nil
}

// open finds the project above the working directory and wires the engine to it. A
// board.toml that does not load is boardErr, and the engine gets board.Unloaded.
func open(newRepo NewRepo) (e *engine.Engine, boardErr error, err error) {
	root, err := projectRoot()
	if err != nil {
		return nil, nil, err
	}
	configPath, err := boardConfig(root)
	if err != nil {
		return nil, nil, err
	}
	return openBoard(root, configPath, newRepo, true)
}

// boardConfig is the config.toml a command run in the project at root uses: "" (the machine's)
// when BERIMBAU_CONFIG is set, the project is not registered in boards.toml, or its board names
// no `config`. A boards.toml that does not load is an error, never a fallback.
func boardConfig(root string) (string, error) {
	if os.Getenv("BERIMBAU_CONFIG") != "" {
		return "", nil
	}
	reg, err := boards.LoadDefault()
	if err != nil {
		return "", fmt.Errorf("boards.toml: %w", err)
	}
	b, _ := reg.Find(root)
	return b.Config, nil
}

// openBoard wires the engine to the project at root, with the config.toml at configPath ("" =
// the machine's). With fill false (a neighbour) no identity is an error: gh never runs.
func openBoard(root, configPath string, newRepo NewRepo, fill bool) (e *engine.Engine, boardErr error, err error) {
	cfg, pages, err := openStore(root, configPath, fill)
	if err != nil {
		return nil, nil, err
	}
	// An agent or a check must not give consent by running tick, as it cannot run take.
	if os.Getenv("BERIMBAU_CONTRACT") != "" {
		cfg.AutoTake = false
	}
	mach, entry := machineFor(root, configPath, cfg, newRepo)
	maxWIP := entry.MaxWIP
	capacity := cfg.WIP
	if maxWIP > 0 {
		capacity = min(capacity, maxWIP)
	}
	if mach != nil {
		capacity = min(capacity, mach.WIP)
	}
	b, boardErr := board.Load(root)
	if b == nil {
		b = board.Unloaded(root)
	} else if capacity > 1 && b.Workspace == "" {
		b, boardErr = board.Unloaded(root), fmt.Errorf("config: %s: wip = %d needs a workspace hook: board.toml has no `workspace`, "+
			"so up to %d cards would share one working tree; set wip = 1 or add the hook (berimbau help flow)", cfg.Path, capacity, capacity)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	cached := cachedPages(root, cfg, pages)
	return engine.Open(engine.Deps{
		Machine:    mach,
		MaxWIP:     maxWIP,
		Paused:     entry.Paused,
		Released:   func() { _ = machine.Wake() }, // a tick woken under the lock was turned away
		Pages:      cached.pages,
		Memo:       cached.memo,
		Closed:     cached.closed,
		CanRun:     cached.canRun,
		IDs:        ids.New(),
		Clock:      ids.System(),
		Repo:       newRepo(root),
		Config:     cfg,
		Root:       root,
		Board:      b,
		BoardErr:   boardErr,
		Actor:      event.Actor{Kind: event.ActorHuman, ID: cfg.Identity, Machine: cfg.Machine},
		Supervisor: []string{exe, "__run"},

		UpgradeCommand: upgrade.Command(exe),
	}), boardErr, nil
}

func projectRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return findProject(wd)
}

// ghLogin asks gh who is logged in.
func ghLogin() (string, error) {
	gh, err := exec.LookPath("gh")
	if err != nil {
		return "", err
	}
	out, err := exec.Command(gh, "api", "user", "--jq", ".login").Output()
	return strings.TrimSpace(string(out)), err
}

// openStore reads config.toml and opens the store it names, uncached. A config with no
// identity gets it from gh first when fill is true (the own checkout); otherwise the
// config is only read. configPath "" is the machine's config.toml.
func openStore(root, configPath string, fill bool) (*config.Config, store.Pages, error) {
	cfg, pages, err := storeOf(root, configPath, fill)
	if err == nil {
		err = otherKindThere(cfg.Store)
	}
	if err != nil {
		return nil, nil, err
	}
	return cfg, pages, nil
}

// otherKindThere refuses a store with nothing in it whose root holds a board of the other
// local kind: after an edit of kind alone, every card would seem gone.
func otherKindThere(s config.Store) error {
	holds := func(name string) bool {
		_, err := os.Stat(filepath.Join(s.Root, name))
		return err == nil
	}
	files, database := holds("pages"), holds(sqlitestore.FileName)
	move := "set kind back and move the board with berimbau copy-store (berimbau help config, MOVING A BOARD TO SQLITE)"
	switch {
	case s.Kind == "sqlite" && files && !database:
		return fmt.Errorf(`store: kind is "sqlite", and the board in %s is in files: %s`, s.Root, move)
	case s.Kind == "file" && database && !files:
		return fmt.Errorf(`store: kind is "file", and the board in %s is in SQLite: %s`, s.Root, move)
	}
	return nil
}

// storeOf is openStore for a store that may still be empty beside the board it replaces.
func storeOf(root, configPath string, fill bool) (*config.Config, store.Pages, error) {
	path := configPath
	if path == "" {
		var err error
		if path, err = config.DefaultPath(); err != nil {
			return nil, nil, err
		}
	}
	if fill {
		if err := config.EnsureIdentity(path, ghLogin); err != nil {
			return nil, nil, err
		}
	}
	cfg, err := loadNamed(path, root)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Store.Kind == "ai-memory" {
		key, err := aimemory.ReadKey(cfg.Store.KeyFile)
		if err != nil {
			return nil, nil, fmt.Errorf("config: %s: %w", path, err)
		}
		return cfg, &aimemory.Store{URL: cfg.Store.URL, Workspace: cfg.Store.Workspace, Project: cfg.Store.Project, Key: key}, nil
	}
	if cfg.Store.Kind == "sqlite" {
		return cfg, asUnavailable(&sqlitestore.Store{Root: cfg.Store.Root, Author: cfg.Identity}), nil
	}
	return cfg, asUnavailable(&filestore.Store{Root: cfg.Store.Root, Author: cfg.Identity}), nil
}

// kept are the cached page stores this process has opened. serve opens a board on every
// tick, and what a store remembers between two reads is only good on the same value.
var kept = struct {
	sync.Mutex
	stores map[string]keptStore
}{stores: map[string]keptStore{}}

// keptStore is a cached store and what this process decoded from it.
type keptStore struct {
	pages store.Pages
	memo  *eventlog.Memo
	// closed is the file of folded closed cards, beside the page cache.
	closed *eventlog.Closed
	// canRun keeps what the runners answered, so serve asks again only when it is old.
	canRun *engine.CanRun
}

// underKept sees each store before it is kept: a test counts its reads there.
var underKept = func(p store.Pages) store.Pages { return p }

// overKept sees each kept store after the page cache: a test counts there the pages the
// engine asks for, which the cache answers from its own files.
var overKept = func(p store.Pages) store.Pages { return p }

// cachedPages is pages, the store cfg names, with the wake file and this checkout's cache
// in front: the same value for the same store, cache, writer and key. An edited config
// gets a store of its own.
func cachedPages(root string, cfg *config.Config, pages store.Pages) keptStore {
	dir := engine.CacheDir(root, cfg.Store.ID())
	key := ""
	if s, ok := pages.(*aimemory.Store); ok {
		key = s.Key
	}
	id := strings.Join([]string{dir, cfg.Identity, key}, "\x00")
	kept.Lock()
	defer kept.Unlock()
	if k, ok := kept.stores[id]; ok {
		return k
	}
	below := store.Traced(underKept(pages), spantrace.Below)
	k := keptStore{overKept(store.Traced(store.Cached(machine.Wakes(below), dir), spantrace.Above)), &eventlog.Memo{}, &eventlog.Closed{Path: filepath.Join(dir, "closed.json")}, engine.NewCanRun(nil)}
	kept.stores[id] = k
	return k
}

func findProject(dir string) (string, error) {
	for d := dir; ; {
		if fi, err := os.Stat(filepath.Join(d, ".berimbau")); err == nil && fi.IsDir() {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("no .berimbau/ directory in %s or above it", dir)
		}
		d = parent
	}
}

// unavailable reports the file store's I/O failures as store.ErrUnavailable, as the
// ai-memory store reports an unreachable server.
type unavailable struct{ store.Pages }

// asUnavailable is p behind unavailable, keeping p's Stamp and Scoper when it has them.
func asUnavailable(p store.Pages) store.Pages {
	var st store.Stamper
	var sc store.Scoper
	var ck store.ClosedChecker
	if s, ok := p.(store.Stamper); ok {
		st = stampedUnavailable{s}
	}
	if s, ok := p.(store.Scoper); ok {
		sc = scopedUnavailable{s}
	}
	if c, ok := p.(store.ClosedChecker); ok {
		ck = checkedUnavailable{c}
	}
	return store.With(unavailable{p}, st, sc, ck)
}

type checkedUnavailable struct{ checker store.ClosedChecker }

func (u checkedUnavailable) ClosedCheck(ctx context.Context, card string, rows []store.Summary) (string, bool, error) {
	check, ok, err := u.checker.ClosedCheck(ctx, card, rows)
	return check, ok, storeErr(err)
}

type stampedUnavailable struct{ stamper store.Stamper }

func (u stampedUnavailable) Stamp(ctx context.Context) (string, bool, error) {
	stamp, ok, err := u.stamper.Stamp(ctx)
	return stamp, ok, storeErr(err)
}

type scopedUnavailable struct{ scoper store.Scoper }

func (u scopedUnavailable) ListUnder(ctx context.Context, prefix string) ([]store.Summary, error) {
	rows, err := u.scoper.ListUnder(ctx, prefix)
	return rows, storeErr(err)
}

func (u scopedUnavailable) Names(ctx context.Context, prefix string) ([]string, error) {
	names, err := u.scoper.Names(ctx, prefix)
	return names, storeErr(err)
}

func (u unavailable) Create(ctx context.Context, p store.NewPage) error {
	return storeErr(u.Pages.Create(ctx, p))
}

func (u unavailable) List(ctx context.Context) ([]store.Summary, error) {
	rows, err := u.Pages.List(ctx)
	return rows, storeErr(err)
}

func (u unavailable) Latest(ctx context.Context, path string) (store.Version, error) {
	v, err := u.Pages.Latest(ctx, path)
	return v, storeErr(err)
}

func (u unavailable) First(ctx context.Context, path string) (store.Version, error) {
	v, err := u.Pages.First(ctx, path)
	return v, storeErr(err)
}

func storeErr(err error) error {
	if err == nil || errors.Is(err, store.ErrExists) || errors.Is(err, store.ErrNotFound) {
		return err
	}
	return fmt.Errorf("%w: %w", store.ErrUnavailable, err)
}

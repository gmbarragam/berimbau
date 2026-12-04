// Package cli is the berimbau command line: argument parsing, wiring the engine to the
// project, and text or JSON output.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/ids"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/supervise"
)

const usage = `berimbau sets the rhythm of a board of cards.

usage:
  berimbau new <title> [--body <text>] [--json]
  berimbau move <card> <step> [<reason>] [--json]
  berimbau stop <card> [<reason>] [--json]
  berimbau cancel <card> [<reason>] [--json]
  berimbau status [--json]
  berimbau card <card> [--json]
  berimbau tick [--json]

<card> is a card id or a unique prefix of one. Run berimbau inside a project: a
directory that holds .berimbau/board.toml, or one below it.

tick launches agents and checks that keep running after it returns; run it again,
by hand or from a timer, to see them through.

exit codes: 0 ok, 1 usage or validation error (for tick: a card failed), 3 store
unavailable
`

const (
	exitOK          = 0
	exitInvalid     = 1
	exitUnavailable = 3
)

type command struct {
	args    string // positional arguments, for the usage error
	min     int    // fewest positional arguments
	max     int    // most, or -1 for no limit
	hasBody bool
	board   bool // needs board.toml; the others run, with a warning, when it does not load
	run     func(ctx context.Context, e *engine.Engine, pos []string, body string) (any, error)
}

var commands = map[string]command{
	"new": {"<title>", 1, -1, true, true, func(ctx context.Context, e *engine.Engine, pos []string, body string) (any, error) {
		return e.New(ctx, strings.Join(pos, " "), body)
	}},
	"move": {"<card> <step> [<reason>]", 2, -1, false, true, func(ctx context.Context, e *engine.Engine, pos []string, _ string) (any, error) {
		return e.Move(ctx, pos[0], pos[1], strings.Join(pos[2:], " "))
	}},
	"stop": {"<card> [<reason>]", 1, -1, false, false, func(ctx context.Context, e *engine.Engine, pos []string, _ string) (any, error) {
		return e.Stop(ctx, pos[0], strings.Join(pos[1:], " "))
	}},
	"cancel": {"<card> [<reason>]", 1, -1, false, false, func(ctx context.Context, e *engine.Engine, pos []string, _ string) (any, error) {
		return e.Cancel(ctx, pos[0], strings.Join(pos[1:], " "))
	}},
	"status": {"", 0, 0, false, false, func(ctx context.Context, e *engine.Engine, _ []string, _ string) (any, error) {
		return e.Status(ctx)
	}},
	"card": {"<card>", 1, 1, false, false, func(ctx context.Context, e *engine.Engine, pos []string, _ string) (any, error) {
		return e.Card(ctx, pos[0])
	}},
}

// Main runs one command and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitInvalid
	}
	name := args[0]
	switch name {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK
	case "__run":
		if len(args) != 2 {
			fmt.Fprintln(stderr, "usage: berimbau __run <run dir>")
			return exitInvalid
		}
		return supervise.Main(args[1])
	case "tick":
		return tick(args[1:], stdout, stderr)
	}
	cmd, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "berimbau: unknown command %q\n\n%s", name, usage)
		return exitInvalid
	}
	pos, asJSON, body, err := parse(name, cmd, args[1:])
	if err != nil {
		fmt.Fprintf(stderr, "berimbau %s: %v\nusage: berimbau %s %s\n", name, err, name, cmd.args)
		return exitInvalid
	}
	e, boardErr, err := open()
	if err == nil && boardErr != nil {
		if cmd.board {
			err = boardErr
		} else {
			fmt.Fprintf(stderr, "berimbau %s: warning: no card advances until the board loads: %v\n", name, boardErr)
		}
	}
	if err == nil {
		var out any
		if out, err = cmd.run(context.Background(), e, pos, body); err == nil {
			err = render(stdout, out, asJSON)
		}
	}
	return exitCode(stderr, name, err)
}

// tick runs one tick and reports each card it failed on.
func tick(args []string, stdout, stderr io.Writer) int {
	_, asJSON, _, err := parse("tick", command{max: 0}, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau tick: %v\nusage: berimbau tick [--json]\n", err)
		return exitInvalid
	}
	e, boardErr, err := open()
	if err == nil {
		err = boardErr
	}
	if err != nil {
		return exitCode(stderr, "tick", err)
	}
	res, err := e.Tick(context.Background())
	if err == nil {
		err = render(stdout, res, asJSON)
	}
	if err != nil {
		return exitCode(stderr, "tick", err)
	}
	code := exitOK
	for _, c := range res.Cards {
		if c.Err != nil {
			fmt.Fprintf(stderr, "berimbau tick: card %s: %v\n", c.Card, c.Err)
			code = exitInvalid
		}
	}
	return code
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

// parse reads flags anywhere among the positional arguments; "--" ends the flags.
func parse(name string, cmd command, args []string) (pos []string, asJSON bool, body string, err error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&asJSON, "json", false, "")
	if cmd.hasBody {
		fs.StringVar(&body, "body", "", "")
	}
	for {
		if err := fs.Parse(args); err != nil {
			return nil, false, "", err
		}
		rest := fs.Args()
		if n := len(args) - len(rest); n > 0 && args[n-1] == "--" {
			pos = append(pos, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		pos, args = append(pos, rest[0]), rest[1:]
	}
	switch {
	case len(pos) < cmd.min:
		return nil, false, "", fmt.Errorf("missing arguments")
	case cmd.max >= 0 && len(pos) > cmd.max:
		return nil, false, "", fmt.Errorf("too many arguments")
	}
	return pos, asJSON, body, nil
}

// open finds the project above the working directory and wires the engine to it. A
// board.toml that does not load is boardErr, and the engine has no board.
func open() (e *engine.Engine, boardErr error, err error) {
	wd, err := os.Getwd()
	if err != nil {
		return nil, nil, err
	}
	root, err := findProject(wd)
	if err != nil {
		return nil, nil, err
	}
	path, err := config.DefaultPath()
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.Load(path, root)
	if err != nil {
		return nil, nil, err
	}
	b, boardErr := board.Load(root)
	exe, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	files := &filestore.Store{Root: cfg.Store.Root, Author: cfg.Identity}
	return engine.Open(engine.Deps{
		Pages:      store.Cached(unavailable{files}, filepath.Join(root, ".berimbau", "runs", "cache")),
		IDs:        ids.New(),
		Clock:      ids.System(),
		Flow:       func() string { return flowVersion(root) },
		Config:     cfg,
		Root:       root,
		Board:      b,
		Actor:      event.Actor{Kind: event.ActorHuman, ID: cfg.Identity, Machine: cfg.Machine},
		Supervisor: []string{exe, "__run"},
	}), boardErr, nil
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

// flowVersion is the git tree hash of .berimbau/ at HEAD, or "unversioned" when the
// board is not committed (the flow check that needs it is step 3).
func flowVersion(root string) string {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD:.berimbau").Output()
	if err != nil {
		return "unversioned"
	}
	return strings.TrimSpace(string(out))
}

// unavailable reports the file store's I/O failures as store.ErrUnavailable, as the
// ai-memory store will report an unreachable server.
type unavailable struct{ store.Pages }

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

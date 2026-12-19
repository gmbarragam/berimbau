package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
	"berimbau/internal/state"
)

const boardsUsage = "usage: berimbau boards [pause|resume|remove <board>] [add [<path>]] [--json]\n" +
	"       berimbau boards scan [<dir>] [--depth <n>] [-i|--interactive] [--json]"

// pausedLine is what status and inbox say of a paused board.
const pausedLine = "paused: no new runs start here; inside the project: berimbau boards resume ."

// pausedInbox is the inbox of a paused board.
type pausedInbox []engine.InboxItem

// inboxOf is e's inbox, as the inbox command prints it.
func inboxOf(ctx context.Context, e *engine.Engine) (any, error) {
	items, err := e.Inbox(ctx)
	if err == nil && e.Paused() {
		return pausedInbox(items), nil
	}
	return items, err
}

// boardsAction is what a subcommand of boards does to the board it names.
type boardsAction int

const (
	actPause boardsAction = iota
	actResume
	actRemove
	actAdd
)

// boardsActions are the subcommands of boards that act on one board; scan is apart.
var boardsActions = map[string]boardsAction{"pause": actPause, "resume": actResume, "remove": actRemove, "add": actAdd}

// boardsCmd is `boards`: list the machine's boards, pause, resume, remove or add one, or
// scan a directory for them.
func boardsCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	if len(args) > 0 && args[0] == "scan" {
		return scanCmd(ctx, args[1:], stdin, stdout, stderr, newRepo)
	}
	a, err := parse("boards", ownSpecs["boards"], args)
	var act boardsAction
	var known bool
	if err == nil && len(a.pos) > 0 {
		act, known = boardsActions[a.pos[0]]
	}
	switch {
	case err != nil:
	case len(a.pos) == 0:
		return listBoards(ctx, a.json, stdout, stderr, newRepo)
	case !known:
		err = fmt.Errorf("unknown subcommand %q", a.pos[0])
	case len(a.pos) < 2 && act != actAdd:
		err = errors.New("missing <board>")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau boards: %v\n%s\n", err, boardsUsage)
		return exitInvalid
	}
	// As the people commands: an agent or a check must not stop or start the work.
	if os.Getenv("BERIMBAU_CONTRACT") != "" {
		return exitCode(stderr, "boards", errors.New("people commands cannot run inside an agent or a check"))
	}
	if act == actAdd {
		path := "."
		if len(a.pos) > 1 {
			path = a.pos[1]
		}
		return exitCode(stderr, "boards", boardsAdd(stdout, path, a.json))
	}
	if act == actRemove {
		return exitCode(stderr, "boards", removeBoard(ctx, stdout, newRepo, a.pos[1], a.json))
	}
	return exitCode(stderr, "boards", setPaused(stdout, a.pos[1], act == actPause, a.json))
}

// removeBoard is boards remove: it drops the board's table from boards.toml and nothing
// else, no event and nothing in the project. A running card of the board stops it.
func removeBoard(ctx context.Context, w io.Writer, newRepo NewRepo, arg string, asJSON bool) error {
	file, err := boards.DefaultPath()
	if err != nil {
		return err
	}
	real, err := boards.LoadReal(file)
	if err != nil {
		return err
	}
	b, root, found, err := resolveBoard(real, arg, true)
	if errors.Is(err, boards.ErrNoBoard) {
		err, found, root = nil, false, arg
	}
	if err != nil {
		return err
	}
	if !found {
		name := arg
		if arg == "." {
			name = filepath.Base(root)
		}
		if asJSON {
			return render(w, map[string]any{"name": name, "path": root, "removed": false}, true)
		}
		_, err = fmt.Fprintln(w, name+" is not registered")
		return err
	}
	name := real.Name(b)
	if err := refuseRunning(ctx, name, b, newRepo); err != nil {
		return err
	}
	raw, err := boards.Load(file)
	if err != nil {
		return err
	}
	removed := raw.Remove(b.Path)
	if removed {
		if err := raw.Save(); err != nil {
			return err
		}
		_ = machine.Wake() // a sleeping serve sees the change now
	}
	if asJSON {
		return render(w, map[string]any{"name": name, "path": b.Path, "removed": removed}, true)
	}
	_, err = fmt.Fprintln(w, "removed "+name)
	return err
}

// refuseRunning is an error naming every running card of b, or when b does not read. A
// board without .berimbau/ has no cards.
func refuseRunning(ctx context.Context, name string, b boards.Board, newRepo NewRepo) error {
	if !hasBoard(b.Path) {
		return nil
	}
	e, err := openChecked(b.Path, b.Config, newRepo, false)
	var o engine.Overview
	if err == nil {
		o, err = e.Overview(ctx, false)
	}
	if err != nil {
		return fmt.Errorf("cannot remove %s: cannot tell whether a card is running: %w", name, err)
	}
	var lines []string
	for _, v := range o.Cards {
		if v.Card.Status == state.Running {
			lines = append(lines, fmt.Sprintf("cannot remove %s: card %s is running; stop it first: berimbau stop %s (inside %s)",
				name, v.Card.ID, v.Card.ID, b.Path))
		}
	}
	if len(lines) > 0 {
		return errors.New(strings.Join(lines, "\n"))
	}
	return nil
}

// resolveBoard is the board arg names among the real paths, as the list names them. "." is
// the project the working directory is in; its root comes back even when no board is
// registered for it (found is false then, and so for a name or path that matches nothing).
// An ambiguous name is an error.
//
// gone is for remove: a project whose .berimbau/ was deleted is still the project the
// working directory is in (its git root, else the directory), so that remove can run twice.
func resolveBoard(real *boards.Registry, arg string, gone bool) (b boards.Board, root string, found bool, err error) {
	if arg == "." {
		if root, err = projectRoot(); err != nil {
			if !gone {
				return b, "", false, err
			}
			if root, err = goneRoot(); err != nil {
				return b, "", false, err
			}
		}
		b, found = real.Find(root)
		return b, root, found, nil
	}
	if b, err = real.Lookup(arg); err != nil {
		return b, arg, false, err // boards.ErrNoBoard when nothing matches
	}
	return b, b.Path, true, nil
}

// goneRoot is the nearest directory with a .git at or above the working directory, else
// the working directory.
func goneRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := wd; ; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d, nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return wd, nil
		}
		d = parent
	}
}

// setPaused is boards pause and boards resume. Only boards.toml is written: no event.
func setPaused(w io.Writer, arg string, paused, asJSON bool) error {
	file, err := boards.DefaultPath()
	if err != nil {
		return err
	}
	// The board is found among the real paths, as the list names them, and set in the
	// file as it is written, so that no entry is rewritten or dropped.
	real, err := boards.LoadReal(file)
	if err != nil {
		return err
	}
	b, root, found, err := resolveBoard(real, arg, false)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%s is not a registered board: run `berimbau boards` for the list", root)
	}
	name := real.Name(b)
	raw, err := boards.Load(file)
	if err != nil {
		return err
	}
	changed := raw.SetPaused(b.Path, paused)
	if changed {
		if err := raw.Save(); err != nil {
			return err
		}
		_ = machine.Wake() // a sleeping serve sees the change now
	}
	if asJSON {
		return render(w, map[string]any{"name": name, "path": b.Path, "paused": paused}, true)
	}
	said := map[bool]string{true: "paused " + name, false: "resumed " + name}[paused]
	if !changed {
		said = map[bool]string{true: name + " is already paused", false: name + " is not paused"}[paused]
	}
	_, err = fmt.Fprintln(w, said)
	return err
}

// listedBoard is one board of `boards`. The counts are nil when the board is missing or
// does not read.
type listedBoard struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	State   string `json:"state"` // active, paused or missing
	Paused  bool   `json:"paused"`
	Running *int   `json:"running,omitempty"`
	Waiting *int   `json:"waiting,omitempty"`
	Used    *int   `json:"used,omitempty"`
	WIP     *int   `json:"wip,omitempty"`
	Error   string `json:"error,omitempty"`
}

// listBoards reads every registered board, in file order, as allBoards does.
func listBoards(ctx context.Context, asJSON bool, stdout, stderr io.Writer, newRepo NewRepo) int {
	reg, err := boards.LoadDefault()
	if err != nil {
		return exitCode(stderr, "boards", err)
	}
	code := exitOK
	list := []listedBoard{}
	for _, b := range reg.Boards {
		l := listedBoard{Name: reg.Name(b), Path: b.Path, State: boardState(b), Paused: b.Paused}
		if l.State != "missing" {
			if err := l.count(ctx, b, newRepo); err != nil {
				l.Error = err.Error()
				code = codeOfBoard(code, err)
			}
		}
		list = append(list, l)
	}
	switch {
	case asJSON:
		err = render(stdout, map[string]any{"boards": list}, true)
	case len(list) == 0:
		_, err = fmt.Fprintln(stdout, "no boards registered (berimbau init registers one)")
	default:
		err = boardsTable(stdout, list)
	}
	if err != nil {
		return exitCode(stderr, "boards", err)
	}
	return code
}

// count fills in the counts of the board at b.
func (l *listedBoard) count(ctx context.Context, b boards.Board, newRepo NewRepo) error {
	e, err := openChecked(b.Path, b.Config, newRepo, false)
	if err != nil {
		return err
	}
	o, err := e.Overview(ctx, false)
	if err != nil {
		return err
	}
	var running, waiting int
	for _, v := range o.Cards {
		switch v.Card.Status {
		case state.Running:
			running++
		case state.AwaitingHuman:
			waiting++
		}
	}
	l.Running, l.Waiting, l.Used, l.WIP = &running, &waiting, &o.Used, &o.WIP
	return nil
}

// boardsTable is one line per board, in padded columns.
func boardsTable(w io.Writer, list []listedBoard) error {
	rows := make([][]string, len(list))
	var widths [6]int
	for i, l := range list {
		row := []string{clipLine(l.Name, maxAgentLine), l.Path, l.State}
		switch {
		case l.Error != "":
			row = append(row, "error: "+strings.ReplaceAll(l.Error, "\n", "; "))
		case l.Running != nil:
			row = append(row, fmt.Sprintf("%d running", *l.Running), fmt.Sprintf("%d waiting for you", *l.Waiting),
				fmt.Sprintf("wip %d/%d", *l.Used, *l.WIP))
		}
		for c, cell := range row {
			// The error ends its line, so it widens no column.
			if c < 3 || l.Error == "" {
				widths[c] = max(widths[c], utf8.RuneCountInString(cell))
			}
		}
		rows[i] = row
	}
	var b strings.Builder
	for _, row := range rows {
		for c, cell := range row {
			if c < len(row)-1 {
				cell = pad(cell, widths[c]) + "  "
			}
			b.WriteString(cell)
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}

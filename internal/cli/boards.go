package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
	"berimbau/internal/state"
)

const boardsUsage = "usage: berimbau boards [pause|resume <board>] [--json]"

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

// boardsActions are the subcommands of boards, by whether each pauses the board.
var boardsActions = map[string]bool{"pause": true, "resume": false}

// boardsCmd is `boards`: list the machine's boards, or pause or resume one.
func boardsCmd(args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("boards", ownSpecs["boards"], args)
	var pause, known bool
	if err == nil && len(a.pos) > 0 {
		pause, known = boardsActions[a.pos[0]]
	}
	switch {
	case err != nil:
	case len(a.pos) == 0:
		return listBoards(a.json, stdout, stderr, newRepo)
	case !known:
		err = fmt.Errorf("unknown subcommand %q", a.pos[0])
	case len(a.pos) < 2:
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
	return exitCode(stderr, "boards", setPaused(stdout, a.pos[1], pause, a.json))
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
	var b boards.Board
	if arg == "." {
		root, err := projectRoot()
		if err != nil {
			return err
		}
		var ok bool
		if b, ok = real.Find(root); !ok {
			return fmt.Errorf("%s is not a registered board: run `berimbau boards` for the list", root)
		}
	} else if b, err = real.Lookup(arg); err != nil {
		return err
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
func listBoards(asJSON bool, stdout, stderr io.Writer, newRepo NewRepo) int {
	reg, err := boards.LoadDefault()
	if err != nil {
		return exitCode(stderr, "boards", err)
	}
	code := exitOK
	list := []listedBoard{}
	for _, b := range reg.Boards {
		l := listedBoard{Name: reg.Name(b), Path: b.Path, State: "active", Paused: b.Paused}
		switch {
		case !hasBoard(b.Path):
			l.State = "missing"
		default:
			if b.Paused {
				l.State = "paused"
			}
			if err := l.count(b, newRepo); err != nil {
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
func (l *listedBoard) count(b boards.Board, newRepo NewRepo) error {
	e, err := openChecked(b.Path, b.Config, newRepo, false)
	if err != nil {
		return err
	}
	o, err := e.Overview(context.Background(), false)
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

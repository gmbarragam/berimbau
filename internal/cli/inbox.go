package cli

// `inbox -i`: a front end over ok, back, take and stop that draws the inbox and reads
// single keys. It adds no event and no rule.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

type action struct {
	key  rune
	name string
}

var (
	approveAction = action{'a', "approve"}
	rejectAction  = action{'r', "back"}
	takeAction    = action{'t', "take"}
	stopAction    = action{'s', "stop"}
	prAction      = action{'o', "PR"}
)

// actionsFor is what me may do on row. It is the only place that decides validity:
// the footer shows its list and the keys dispatch on it.
func actionsFor(row inboxRow, me string, boardOK bool) []action {
	kind, c := row.item.Kind, row.view.Card
	var out []action
	if kind == string(event.FlowBehind) { // about the board: no card to act on
		return out
	}
	// The engine refuses every write to a card from a newer berimbau.
	if c.NewerEvent != "" {
		if row.workspace != "" {
			out = append(out, prAction)
		}
		return out
	}
	if kind == "gate" && c.MayDecide(me) {
		out = append(out, approveAction)
	}
	// Back reads the board, so it is never offered without one.
	if (kind == "gate" || kind == "held") && c.MayDecide(me) && boardOK {
		out = append(out, rejectAction)
	}
	if (kind == "needs_take" || kind == "assigned" || kind == "stopped") && c.Status != state.Done {
		out = append(out, takeAction)
	}
	if c.Status != state.Stopped && c.Status != state.Failed && c.Status != state.Done {
		out = append(out, stopAction)
	}
	if row.workspace != "" {
		out = append(out, prAction)
	}
	return out
}

// lastSummary is the summary of the card's latest run_ended, "" when there is none.
func lastSummary(v engine.View) string {
	for _, r := range slices.Backward(v.Records) {
		if r.Kind == event.RunEnded || r.Kind == event.RunLimited {
			return r.Text["summary"]
		}
	}
	return ""
}

type inbox struct {
	session
	open opener

	rows     []inboxRow
	me       string
	boardErr error
	paused   bool
	sel, top int
	detail   bool
}

// inboxSession runs `inbox -i` until the person quits or the input ends, and returns
// the exit code. open is read again before each reload and each action, as tick does.
func inboxSession(ctx context.Context, in io.Reader, out, stderr io.Writer, size func() winSize, open opener) int {
	br := bufio.NewReader(in)
	s := &inbox{session: session{ctx: ctx, next: func() (key, error) { return readKey(br) }, out: out, size: size, prs: map[prKey]prLookup{}}, open: open}
	s.draw = s.screen
	err := s.run()
	if errors.Is(err, errQuit) || errors.Is(err, io.EOF) {
		err = nil
	}
	fmt.Fprintln(out)
	return exitCode(stderr, "inbox", err)
}

func (s *inbox) run() error {
	if err := s.load(); err != nil {
		return err
	}
	for {
		s.draw(nil)
		k, err := s.next()
		if err != nil {
			return err
		}
		if k.code == keyIgnore {
			continue
		}
		if err := s.handle(k); err != nil {
			return err
		}
	}
}

// load reads the inbox again. The selection stays on the same card and kind, else at
// the same index.
func (s *inbox) load() error {
	ctx := s.ctx
	e, boardErr, err := s.open()
	if err != nil {
		return err
	}
	items, err := e.Inbox(ctx)
	if err != nil {
		return err
	}
	rows := make([]inboxRow, len(items))
	for i, it := range items {
		var view engine.View
		if it.Card != "" { // else about the board: there is no card to read
			if view, err = e.Card(ctx, it.Card); err != nil {
				return err
			}
		}
		if rows[i], err = newRow(e, it, view); err != nil {
			return err
		}
	}
	at := -1
	if s.sel < len(s.rows) {
		was := s.rows[s.sel].item
		at = slices.IndexFunc(rows, func(r inboxRow) bool { return r.item.Card == was.Card && r.item.Kind == was.Kind })
	}
	if at < 0 {
		at = max(0, min(s.sel, len(rows)-1))
	}
	s.rows, s.sel, s.me, s.boardErr, s.paused = rows, at, e.Me(), boardErr, e.Paused()
	return nil
}

func (s *inbox) actions() []action {
	return actionsFor(s.offered(s.rows[s.sel]), s.me, s.boardErr == nil)
}

func (s *inbox) handle(k key) error {
	s.msg = nil
	switch {
	case k.code == keyCtrlC, k.code == keyRune && k.r == 'q':
		return errQuit
	case k.code == keyEsc:
		if !s.detail {
			return errQuit
		}
		s.detail = false
	case k.code == keyUp, k.code == keyRune && k.r == 'k':
		if !s.detail && s.sel > 0 {
			s.sel--
		}
	case k.code == keyDown, k.code == keyRune && k.r == 'j':
		if !s.detail && s.sel < len(s.rows)-1 {
			s.sel++
		}
	case k.code == keyEnter:
		if len(s.rows) > 0 {
			s.detail = true
			s.lookupPR(s.rows[s.sel])
		}
	case k.code == keyRune:
		return s.act(k.r)
	}
	return nil
}

// act runs the action r stands for, when the selected item offers it.
func (s *inbox) act(r rune) error {
	i, offered := -1, []action(nil)
	var row *inboxRow
	if len(s.rows) > 0 {
		offered, row = s.actions(), &s.rows[s.sel]
		i = slices.IndexFunc(offered, func(a action) bool { return a.key == r })
	}
	if i < 0 {
		s.unavailable(r, prAction.key, row)
		return nil
	}
	a, id := offered[i], row.item.Card
	switch a {
	case approveAction, stopAction:
		name := "ok"
		if a == stopAction {
			name = "stop"
		}
		if yes, err := s.confirmed(*row, a.name); err != nil || !yes {
			return err
		}
		return s.decide(*row, a, name, id)
	case takeAction:
		return s.decide(*row, a, "take", id)
	case rejectAction:
		reason, send, err := s.reason(*row)
		if err != nil || !send {
			return err
		}
		return s.decide(*row, a, "back", id, reason)
	case prAction:
		s.openPR(*row)
	}
	return nil
}

// decide writes and reads the inbox again.
func (s *inbox) decide(row inboxRow, a action, name string, pos ...string) error {
	if err := s.write(s.open, &row, a.name, name, call{pos: pos}); err != nil {
		return err
	}
	s.detail = false
	return s.load()
}

// screen clears the screen and shows the list or the detail view, with prompt in place
// of the keys when there is one.
func (s *inbox) screen(prompt []string) {
	size := s.size()
	var below []string
	below = append(below, s.msg...)
	below = append(below, prompt...)
	if s.detail {
		s.show(s.detailLines(below, prompt == nil))
	} else {
		s.show(s.listLines(size, below, prompt == nil))
	}
}

func keyHelp(actions []action) string {
	var b strings.Builder
	for _, a := range actions {
		fmt.Fprintf(&b, "%c %s · ", a.key, a.name)
	}
	return b.String()
}

func (s *inbox) listLines(size winSize, below []string, keys bool) []string {
	var warning []string
	if s.boardErr != nil {
		warning = []string{fmt.Sprintf("warning: no card advances until the board loads: %v", s.boardErr)}
	}
	below = append(warning, below...)
	// The pause is drawn with the screen: a line printed before the first clear is lost.
	var above []string
	if s.paused {
		above = []string{pausedLine}
	}
	var footer []string
	if keys {
		help := "q quit"
		if len(s.rows) > 0 {
			help = keyHelp(s.actions()) + "enter open · j/k move · " + help
		}
		footer = []string{"", cut(help, size.cols)}
	}
	if len(s.rows) == 0 {
		return slices.Concat(above, []string{"nothing waits for you"}, below, footer)
	}

	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	cell := func(v string) string { return cut(v, size.cols) }
	for _, r := range s.rows {
		it := r.item
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.Kind, cell(it.Title), cell(it.Step), cell(it.Reason), cell(r.question))
	}
	tw.Flush()
	all := strings.Split(strings.TrimRight(table.String(), "\n"), "\n")

	// The header and the footer's two lines are fixed; a long message line wraps.
	height := room(size.rows-1-len(footer), size.cols, slices.Concat(above, below))
	s.top = scroll(s.top, s.sel, len(all), height)

	lines := []string{cut(fmt.Sprintf("inbox: %d of %d", s.sel+1, len(all)), size.cols)}
	for i := s.top; i < min(len(all), s.top+height); i++ {
		mark := "  "
		if i == s.sel {
			mark = "> "
		}
		lines = append(lines, cut(mark+all[i], size.cols))
	}
	return slices.Concat(above, lines, below, footer)
}

func (s *inbox) detailLines(below []string, keys bool) []string {
	lines := append([]string{s.detailText(s.rows[s.sel])}, below...)
	if keys {
		lines = append(lines, "", keyHelp(s.actions())+"esc back · q quit")
	}
	return lines
}

// interactiveInbox is `inbox -i`: it refuses without a person on a terminal, before it
// opens anything, and runs the session in raw mode.
func interactiveInbox(ctx context.Context, a call, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	var err error
	switch {
	case os.Getenv("BERIMBAU_CONTRACT") != "":
		err = errors.New("people commands cannot run inside an agent or a check")
	case a.json:
		err = errors.New("inbox -i has no --json")
	case !isTerminal(stdin) || !isTerminal(stdout):
		err = errors.New("inbox -i needs a terminal on stdin and stdout; run `berimbau inbox` for the list")
	}
	if err != nil {
		return exitCode(stderr, "inbox", err)
	}
	in, out := stdin.(*os.File), stdout.(*os.File) // isTerminal holds only for files
	restore, err := rawMode(in)
	if err != nil {
		return exitCode(stderr, "inbox", err)
	}
	defer restore()
	return inboxSession(ctx, in, out, stderr, func() winSize { return windowSize(out) },
		func() (*engine.Engine, error, error) { return open(newRepo) })
}

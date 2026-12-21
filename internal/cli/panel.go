package cli

// The panel is what `berimbau` with no arguments opens on a terminal: every registered
// board, what waits for the person first. It writes only through the ok, back and add
// commands.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/state"
)

// panelInterval is how often the panel reads the boards again.
const panelInterval = 5 * time.Second

// panelActions is the panel's key for each action of actionsFor it offers; take and
// stop are left to `inbox -i`. The names are the commands'.
var panelActions = map[action]action{
	approveAction: {'o', "ok"},
	rejectAction:  {'b', "back"},
	prAction:      {'p', "PR"},
}

// panelBoard is one registered board as the panel last read it.
type panelBoard struct {
	board    boards.Board
	name     string
	problem  string // why the board shows no cards
	boardErr error
	paused   bool
	others   []panelRow // the cards with no inbox item, without done and cancelled ones
	hidden   int        // how many done and cancelled cards there are
}

// panelRow is one line that can be selected: an inbox item, or a card with none, whose
// item has no kind.
type panelRow struct {
	inboxRow
	board   boards.Board
	name    string // the board's
	me      string
	boardOK bool
}

// rowID keeps the selection across reads: a card id alone can be on two boards.
type rowID struct{ board, card, kind string }

func (r panelRow) id() rowID { return rowID{r.board.Path, r.item.Card, r.item.Kind} }

type panel struct {
	session
	newRepo NewRepo

	boards   []panelBoard
	rows     []panelRow // in screen order
	waiting  int        // rows[:waiting] wait for the person
	sel, top int
	tail     int       // lines scrolled past the last row, which no selection reaches
	detail   *panelRow // the card shown in full, as it was read on enter
}

type keyRead struct {
	key key
	err error
}

// keyReader is the one goroutine that reads keys. It reads when asked, so nothing is
// read ahead of the screen the key answers.
type keyReader struct {
	ask   chan struct{}
	got   chan keyRead
	asked bool
}

func readKeys(in io.Reader) *keyReader {
	r := &keyReader{ask: make(chan struct{}, 1), got: make(chan keyRead, 1)}
	go func() {
		br := bufio.NewReader(in)
		for range r.ask {
			k, err := readKey(br)
			r.got <- keyRead{k, err}
		}
	}()
	return r
}

func (r *keyReader) want() {
	if !r.asked {
		r.asked = true
		r.ask <- struct{}{}
	}
}

func (r *keyReader) next() (key, error) {
	r.want()
	k := <-r.got
	r.asked = false
	return k.key, k.err
}

// panelSession runs the panel until the person quits or the input ends, and returns the
// exit code. The boards are read again at each tick.
func panelSession(ctx context.Context, in io.Reader, out, stderr io.Writer, size func() winSize, tick <-chan time.Time, newRepo NewRepo) int {
	keys := readKeys(in)
	defer close(keys.ask)
	p := &panel{session: session{ctx: ctx, next: keys.next, out: out, size: size, prs: map[prKey]prLookup{}}, newRepo: newRepo}
	p.draw = p.screen
	err := p.run(keys, tick)
	if errors.Is(err, errQuit) || errors.Is(err, io.EOF) {
		err = nil
	}
	fmt.Fprintln(out)
	return exitCode(stderr, "panel", err)
}

func (p *panel) run(keys *keyReader, tick <-chan time.Time) error {
	if err := p.load(); err != nil {
		return err
	}
	for {
		p.draw(nil)
		keys.want()
		select {
		case <-tick:
			// The panel stays open: a PR can appear, or gh answer, after a failed lookup.
			maps.DeleteFunc(p.prs, func(_ prKey, l prLookup) bool { return l.url == "" })
			p.reload()
		case k := <-keys.got:
			keys.asked = false
			if k.err != nil {
				return k.err
			}
			if k.key.code == keyIgnore {
				continue
			}
			if err := p.handle(k.key); err != nil {
				return err
			}
		}
	}
}

// opener opens b's engine. No identity is an error there: gh never runs to fill one.
func (p *panel) opener(b boards.Board) opener {
	return func() (*engine.Engine, error, error) { return openBoard(b.Path, b.Config, p.newRepo, false) }
}

// reload keeps the screen as it was when the boards cannot be listed.
func (p *panel) reload() {
	if err := p.load(); err != nil {
		p.msg = []string{err.Error()}
	}
}

// load reads boards.toml and every board in it again. The selection stays on the same
// board, card and kind, else at the same index.
func (p *panel) load() error {
	reg, err := boards.LoadDefault()
	if err != nil {
		return err
	}
	var all []panelBoard
	var rows []panelRow
	for _, b := range reg.Boards {
		pb := panelBoard{board: b, name: reg.Name(b)}
		waiting, err := p.read(&pb)
		if err != nil {
			pb.problem, pb.others, pb.hidden = "error: "+err.Error(), nil, 0
		} else {
			rows = append(rows, waiting...)
		}
		all = append(all, pb)
	}
	// An event id is causal per card and a wall clock can step back, so ids order them.
	slices.SortStableFunc(rows, func(a, b panelRow) int { return cmp.Compare(b.item.Since, a.item.Since) })
	waiting := len(rows)
	for _, pb := range all {
		rows = append(rows, pb.others...)
	}
	at := -1
	if p.sel < len(p.rows) {
		was := p.rows[p.sel].id()
		at = slices.IndexFunc(rows, func(r panelRow) bool { return r.id() == was })
	}
	if at < 0 {
		at = max(0, min(p.sel, len(rows)-1))
	}
	p.boards, p.rows, p.waiting, p.sel = all, rows, waiting, at
	return nil
}

// read fills pb from one snapshot of its board and returns what waits for the person.
func (p *panel) read(pb *panelBoard) ([]panelRow, error) {
	if !hasBoard(pb.board.Path) {
		pb.problem = "missing (no .berimbau/ there)"
		return nil, nil
	}
	e, boardErr, err := p.opener(pb.board)()
	if err != nil {
		return nil, err
	}
	data, err := e.Panel(p.ctx)
	if err != nil {
		return nil, err
	}
	pb.boardErr, pb.paused = boardErr, data.Overview.Paused
	row := func(item engine.InboxItem, view engine.View) (panelRow, error) {
		r, err := newRow(e, item, view)
		return panelRow{inboxRow: r, board: pb.board, name: pb.name, me: e.Me(), boardOK: boardErr == nil}, err
	}
	views := map[string]engine.View{}
	for _, v := range data.Overview.Cards {
		views[v.Card.ID] = v
	}
	var waiting []panelRow
	listed := map[string]bool{}
	for _, it := range data.Inbox {
		view := views[it.Card]
		view.Records = data.Records[it.Card]
		r, err := row(it, view)
		if err != nil {
			return nil, err
		}
		waiting, listed[it.Card] = append(waiting, r), true
	}
	for _, v := range data.Overview.Cards {
		c := v.Card
		switch {
		case listed[c.ID]:
		case c.Status == state.Done || c.Status == state.Cancelled:
			pb.hidden++
		default:
			r, err := row(engine.InboxItem{Card: c.ID, Title: c.Title, Step: c.Step}, v)
			if err != nil {
				return nil, err
			}
			pb.others = append(pb.others, r)
		}
	}
	return waiting, nil
}

// current is the row the keys act on: the card in full, else the selected one.
func (p *panel) current() *panelRow {
	switch {
	case p.detail != nil:
		return p.detail
	case p.sel < len(p.rows):
		return &p.rows[p.sel]
	}
	return nil
}

func (p *panel) actions(row panelRow) []action {
	var out []action
	for _, a := range actionsFor(p.offered(row.inboxRow), row.me, row.boardOK) {
		if mine, ok := panelActions[a]; ok {
			out = append(out, mine)
		}
	}
	return out
}

func (p *panel) handle(k key) error {
	p.msg = nil
	switch {
	case k.code == keyCtrlC, k.code == keyRune && k.r == 'q':
		return errQuit
	case k.code == keyEsc:
		if p.detail == nil {
			return errQuit
		}
		p.detail = nil
	case k.code == keyUp, k.code == keyRune && k.r == 'k':
		switch {
		case p.detail != nil:
		case p.tail > 0:
			p.tail--
		case p.sel > 0:
			p.sel--
		}
	case k.code == keyDown, k.code == keyRune && k.r == 'j':
		switch {
		case p.detail != nil:
		case p.sel < len(p.rows)-1:
			p.sel++
		default:
			p.tail++ // screen keeps it within the list
		}
	case k.code == keyEnter:
		if p.detail == nil && p.sel < len(p.rows) {
			p.open(p.rows[p.sel])
		}
	case k.code == keyRune && k.r == 'a':
		return p.add()
	case k.code == keyRune:
		return p.act(k.r)
	}
	return nil
}

// open shows row's card in full, read now.
func (p *panel) open(row panelRow) {
	if row.item.Card != "" {
		e, _, err := p.opener(row.board)()
		if err == nil {
			row.view, err = e.Card(p.ctx, row.item.Card)
		}
		if err != nil {
			p.msg = []string{err.Error()}
			return
		}
		if row.item.Reason == state.ReasonAgentNeedsHuman {
			row.question = lastSummary(row.view)
		}
	}
	p.detail = &row
	p.lookupPR(row.inboxRow)
}

func (p *panel) act(r rune) error {
	row := p.current()
	var offered []action
	var inRow *inboxRow
	if row != nil {
		offered, inRow = p.actions(*row), &row.inboxRow
	}
	if !slices.ContainsFunc(offered, func(a action) bool { return a.key == r }) {
		p.unavailable(r, panelActions[prAction].key, inRow)
		return nil
	}
	// A copy: the prompts and the write are about the row they were opened on.
	on := *row
	switch r {
	case panelActions[approveAction].key:
		if yes, err := p.confirmed(on.inboxRow, "ok"); err != nil || !yes {
			return err
		}
		p.decide(on.board, &on.inboxRow, "ok", on.item.Card)
	case panelActions[rejectAction].key:
		reason, send, err := p.reason(on.inboxRow)
		if err != nil || !send {
			return err
		}
		p.decide(on.board, &on.inboxRow, "back", on.item.Card, reason)
	case panelActions[prAction].key:
		p.openPR(on.inboxRow)
	}
	return nil
}

// decide runs the command on board b and reads the boards again.
func (p *panel) decide(b boards.Board, row *inboxRow, name string, pos ...string) {
	err := p.write(p.opener(b), row, name, name, call{pos: pos})
	said := p.msg
	if err != nil {
		said = []string{fmt.Sprintf("berimbau %s: %v", name, err)}
	}
	p.detail, p.msg = nil, nil
	p.reload() // says only why the boards could not be listed
	p.msg = append(said, p.msg...)
}

// add asks for a card's text and its board, and runs add as typed, which takes it.
func (p *panel) add() error {
	text, send, err := p.edit("add: the first line is the title")
	switch {
	case err != nil:
		return err
	case !send:
		p.msg = []string{"add cancelled"}
		return nil
	case strings.TrimSpace(text) == "":
		p.msg = []string{"a title is required"}
		return nil
	}
	var loads []panelBoard
	for _, b := range p.boards {
		if b.problem == "" && b.boardErr == nil {
			loads = append(loads, b)
		}
	}
	if len(loads) == 0 {
		p.msg = []string{"no board loads: nothing was added"}
		return nil
	}
	def := 0
	if row := p.current(); row != nil {
		def = max(0, slices.IndexFunc(loads, func(b panelBoard) bool { return b.board.Path == row.board.Path }))
	}
	at, ok, err := p.pick(loads, def)
	if err != nil || !ok {
		return err
	}
	p.decide(loads[at].board, nil, "add", strings.TrimSpace(text))
	return nil
}

// pick asks for one of the boards by its number; enter takes def and esc cancels. One
// board is taken without asking.
func (p *panel) pick(list []panelBoard, def int) (at int, ok bool, err error) {
	if len(list) == 1 {
		return 0, true, nil
	}
	typed := ""
	for {
		prompt := []string{"add to which board?"}
		for i, b := range list {
			prompt = append(prompt, fmt.Sprintf("  %d %s", i+1, b.name))
		}
		p.draw(append(prompt, fmt.Sprintf("number (enter: %d, esc: cancel) %s", def+1, typed)))
		k, err := p.next()
		if err != nil {
			return 0, false, err
		}
		switch k.code {
		case keyCtrlC:
			return 0, false, errQuit
		case keyEsc:
			p.msg = []string{"add cancelled"}
			return 0, false, nil
		case keyBackspace:
			typed = typed[:max(0, len(typed)-1)]
		case keyEnter:
			if typed == "" {
				return def, true, nil
			}
			n, _ := strconv.Atoi(typed)
			return n - 1, true, nil
		case keyRune:
			n, err := strconv.Atoi(typed + string(k.r))
			if err != nil || n < 1 || n > len(list) {
				continue
			}
			if n*10 > len(list) { // no longer number starts with it
				return n - 1, true, nil
			}
			typed += string(k.r)
		}
	}
}

// screen clears the screen and shows the boards or the card in full, with prompt in
// place of the keys when there is one.
func (p *panel) screen(prompt []string) {
	size := p.size()
	below := slices.Concat(p.msg, prompt)
	var footer []string
	if prompt == nil {
		var help strings.Builder
		if row := p.current(); row != nil {
			help.WriteString(keyHelp(p.actions(*row)))
		}
		switch {
		case p.detail != nil:
			help.WriteString("a add · esc back · q quit")
		case len(p.rows) > 0:
			help.WriteString("a add · enter open · j/k move · q quit")
		default:
			help.WriteString("a add · q quit")
		}
		footer = []string{"", cut(help.String(), size.cols)}
	}
	if p.detail != nil {
		p.show(slices.Concat([]string{p.detailText(p.detail.inboxRow)}, below, footer))
		return
	}
	lines, at := p.listLines(size.cols)
	height := room(size.rows-len(footer), size.cols, below)
	p.top = scroll(p.top, at, len(lines), height)
	if p.sel == 0 && at < height {
		p.top = 0 // the heading over the first row
	}
	if p.sel < len(p.rows)-1 { // a read can add rows under the selection
		p.tail = 0
	}
	p.tail = max(0, min(p.tail, len(lines)-height-p.top))
	from := p.top + p.tail
	p.show(slices.Concat(lines[from:min(len(lines), from+height)], below, footer))
}

// listLines is every line of the list, and the one of the selected row.
func (p *panel) listLines(cols int) (lines []string, at int) {
	if len(p.boards) == 0 {
		return []string{"no boards registered (berimbau init registers one)"}, 0
	}
	cell := func(v string) string { return cut(v, cols) }
	row := 0
	table := func(rows []panelRow, cells func(panelRow) []string) {
		var b bytes.Buffer
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, r := range rows {
			fields := cells(r)
			for i := range fields {
				fields[i] = cell(fields[i])
			}
			fmt.Fprintln(tw, strings.Join(fields, "\t"))
		}
		tw.Flush() // a Buffer takes every write
		for l := range strings.Lines(b.String()) {
			mark := "  "
			if row == p.sel {
				mark, at = "> ", len(lines)
			}
			lines = append(lines, cut(mark+strings.TrimRight(l, " \n"), cols))
			row++
		}
	}
	lines = append(lines, "waits for you")
	if p.waiting == 0 {
		lines = append(lines, "  nothing")
	}
	table(p.rows[:p.waiting], func(r panelRow) []string {
		return []string{r.name, r.item.Kind, r.item.Title, r.item.Step, r.item.Reason, r.question}
	})
	for _, b := range p.boards {
		head := b.name
		if b.paused {
			head += " (paused)"
		}
		lines = append(lines, "", cell(head))
		// Wrapped, so that a long error is read whole and scrolling still counts lines.
		said := b.problem
		if b.boardErr != nil {
			said = fmt.Sprintf("error: the board does not load: %v", b.boardErr)
		}
		for _, l := range wrap(said, cols-2) {
			lines = append(lines, "  "+l)
		}
		table(b.others, func(r panelRow) []string {
			return []string{r.view.Short, r.item.Title, r.item.Step, status(r.view.Card)}
		})
		if b.hidden > 0 {
			lines = append(lines, fmt.Sprintf("  %d done or cancelled hidden", b.hidden))
		}
	}
	return lines, at
}

// bare is `berimbau` with no arguments: the panel for a person on a terminal, else every
// board's status. A board that does not read is shown in its place and exits 0: only a
// boards.toml that does not load, or an output that cannot be written, fails.
func bare(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	if !isTerminal(stdin) || !isTerminal(stdout) || os.Getenv("BERIMBAU_CONTRACT") != "" {
		_, err := printBoards(ctx, "status", call{}, stdout, newRepo)
		return exitCode(stderr, "status", err)
	}
	in, out := stdin.(*os.File), stdout.(*os.File) // isTerminal holds only for files
	restore, err := rawMode(in)
	if err != nil {
		return exitCode(stderr, "panel", err)
	}
	defer restore()
	ticker := time.NewTicker(panelInterval)
	defer ticker.Stop()
	return panelSession(ctx, in, out, stderr, func() winSize { return windowSize(out) }, ticker.C, newRepo)
}

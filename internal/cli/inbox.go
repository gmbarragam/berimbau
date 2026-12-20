package cli

// `inbox -i`: a front end over Approve, Back, Take and Stop that
// draws the inbox and reads single keys. It adds no event and no rule.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

// inboxRow is one inbox item with what the session shows and decides it by.
type inboxRow struct {
	item      engine.InboxItem
	view      engine.View // Engine.Card(item.Card), with records
	question  string      // item.Detail, or what the agent asked
	workspace string      // the card's directory in this checkout, "" when there is none
}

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

type keyCode int

const (
	keyRune keyCode = iota
	keyUp
	keyDown
	keyEnter
	keyEsc
	keyBackspace
	keyCtrlC
	keyCtrlD
	keyIgnore
)

type key struct {
	code keyCode
	r    rune // keyRune's
}

// readKey decodes one key of a terminal in raw mode. An escape sequence counts only
// when its bytes are already buffered, so a lone ESC is Esc at once.
func readKey(br *bufio.Reader) (key, error) {
	r, _, err := br.ReadRune()
	if err != nil {
		return key{}, err
	}
	switch r {
	case '\r', '\n':
		return key{code: keyEnter}, nil
	case 0x7f, '\b':
		return key{code: keyBackspace}, nil
	case 0x03:
		return key{code: keyCtrlC}, nil
	case 0x04:
		return key{code: keyCtrlD}, nil
	case 0x1b:
		return escapeKey(br), nil
	}
	return key{code: keyRune, r: r}, nil
}

// escapeKey reads what follows an ESC.
func escapeKey(br *bufio.Reader) key {
	if br.Buffered() == 0 {
		return key{code: keyEsc}
	}
	intro, _ := br.ReadByte()
	switch intro {
	case 0x1b: // the first ESC stood alone
		br.UnreadByte()
		return key{code: keyEsc}
	case '[', 'O':
	default:
		return key{code: keyIgnore}
	}
	// CSI parameters run up to a final byte in @..~; SS3 has the final byte only.
	for params := 0; br.Buffered() > 0; params++ {
		b, _ := br.ReadByte()
		if intro == '[' && (b < '@' || b > '~') {
			continue
		}
		switch {
		case params == 0 && b == 'A':
			return key{code: keyUp}
		case params == 0 && b == 'B':
			return key{code: keyDown}
		}
		break
	}
	return key{code: keyIgnore}
}

type winSize struct{ cols, rows int }

// prLookup is what gh said about a card's workspace: a URL, or why there is none.
type prLookup struct{ url, problem string }

var errQuit = errors.New("quit")

type inbox struct {
	ctx  context.Context // the command's, so what a session reads and writes is under it in a trace
	keys *bufio.Reader
	out  io.Writer
	size func() winSize // read at each redraw
	open func() (*engine.Engine, error, error)

	rows     []inboxRow
	me       string
	boardErr error
	paused   bool
	sel, top int
	detail   bool
	msg      []string
	prs      map[string]prLookup // by card, until the next action
}

// inboxSession runs `inbox -i` until the person quits or the input ends, and returns
// the exit code. open is read again before each reload and each action, as tick does.
func inboxSession(ctx context.Context, in io.Reader, out, stderr io.Writer, size func() winSize, open func() (*engine.Engine, error, error)) int {
	s := &inbox{ctx: ctx, keys: bufio.NewReader(in), out: out, size: size, open: open, prs: map[string]prLookup{}}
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
		k, err := readKey(s.keys)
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
		row := inboxRow{item: it, question: it.Detail}
		if it.Card == "" { // about the board: there is no card to read
			rows[i] = row
			continue
		}
		if row.view, err = e.Card(ctx, it.Card); err != nil {
			return err
		}
		if it.Reason == state.ReasonAgentNeedsHuman {
			row.question = lastSummary(row.view)
		}
		dir, err := e.Workspace(it.Card)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			row.workspace = dir
		}
		rows[i] = row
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

// offered is the selected row as actionsFor sees it: once gh found no PR, the row has
// no workspace to ask about.
func (s *inbox) offered() inboxRow {
	row := s.rows[s.sel]
	if p, ok := s.prs[row.item.Card]; ok && p.url == "" {
		row.workspace = ""
	}
	return row
}

func (s *inbox) actions() []action { return actionsFor(s.offered(), s.me, s.boardErr == nil) }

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
			s.lookupPR()
		}
	case k.code == keyRune:
		return s.act(k.r)
	}
	return nil
}

// act runs the action r stands for, when the selected item offers it.
func (s *inbox) act(r rune) error {
	i, offered := -1, []action(nil)
	if len(s.rows) > 0 {
		offered = s.actions()
		i = slices.IndexFunc(offered, func(a action) bool { return a.key == r })
	}
	if i < 0 {
		s.msg = []string{fmt.Sprintf("%c is not available here", r)}
		if r == prAction.key && len(s.rows) > 0 {
			if p := s.prs[s.rows[s.sel].item.Card]; p.problem != "" {
				s.msg = append(s.msg, p.problem)
			}
		}
		return nil
	}
	row := s.rows[s.sel]
	id := row.item.Card
	switch offered[i] {
	case approveAction:
		return s.confirmed(row, approveAction, func(ctx context.Context, e *engine.Engine) (any, error) {
			return e.Approve(ctx, id, "")
		})
	case stopAction:
		return s.confirmed(row, stopAction, func(ctx context.Context, e *engine.Engine) (any, error) {
			return e.Stop(ctx, id, "")
		})
	case takeAction:
		return s.write(row, takeAction, func(ctx context.Context, e *engine.Engine) (any, error) {
			return e.Take(ctx, id)
		})
	case rejectAction:
		reason, send, err := s.edit(row)
		switch {
		case err != nil:
			return err
		case !send:
			s.msg = []string{"back cancelled"}
			return nil
		case strings.TrimSpace(reason) == "":
			s.msg = []string{"a reason is required"}
			return nil
		}
		return s.write(row, rejectAction, func(ctx context.Context, e *engine.Engine) (any, error) {
			return e.Back(ctx, id, reason, "")
		})
	case prAction:
		s.openPR()
	}
	return nil
}

type engineCall func(context.Context, *engine.Engine) (any, error)

// confirmed asks y/N first: one stray key must not decide a gate or kill a run.
func (s *inbox) confirmed(row inboxRow, a action, do engineCall) error {
	s.draw([]string{fmt.Sprintf("%s %q at step %s? [y/N]", a.name, firstLine(row.item.Title), row.item.Step)})
	k, err := readKey(s.keys)
	switch {
	case err != nil:
		return err
	case k.code == keyCtrlC:
		return errQuit
	case k.code != keyRune || k.r != 'y' && k.r != 'Y':
		s.msg = []string{a.name + " not confirmed"}
		return nil
	}
	return s.write(row, a, do)
}

// edit reads a reason of any number of lines: Ctrl-D sends it and Esc cancels.
func (s *inbox) edit(row inboxRow) (text string, send bool, err error) {
	var buf []rune
	for {
		s.draw([]string{
			fmt.Sprintf("back %q: why? (enter: new line, ctrl-d: send, esc: cancel)", firstLine(row.item.Title)),
			string(buf),
		})
		k, err := readKey(s.keys)
		if err != nil {
			return "", false, err
		}
		switch k.code {
		case keyCtrlC:
			return "", false, errQuit
		case keyEsc:
			return "", false, nil
		case keyCtrlD:
			return string(buf), true, nil
		case keyEnter:
			buf = append(buf, '\n')
		case keyBackspace:
			buf = buf[:max(0, len(buf)-1)]
		case keyRune:
			if k.r == '\t' || !unicode.IsControl(k.r) {
				buf = append(buf, k.r)
			}
		}
	}
}

// write calls the engine as the command of the same name does, unless the card changed
// since the row was drawn, then runs the notifier pass and reloads.
func (s *inbox) write(row inboxRow, a action, do engineCall) error {
	ctx := s.ctx
	e, boardErr, err := s.open()
	if err != nil {
		return err
	}
	now, err := e.Card(ctx, row.item.Card)
	if err != nil {
		return err
	}
	s.detail = false
	clear(s.prs)
	switch {
	case now.Card.Head != row.view.Card.Head:
		s.msg = []string{fmt.Sprintf("card %s changed since it was listed: nothing was written, look again", row.item.Card)}
		return s.load()
	case a == rejectAction && boardErr != nil:
		s.msg = []string{fmt.Sprintf("back needs the board: %v", boardErr)}
		return s.load()
	}
	var b bytes.Buffer
	out, err := do(ctx, e)
	if err == nil {
		err = render(&b, out, false)
	}
	if err != nil {
		fmt.Fprintf(&b, "berimbau %s: %v\n", a.name, err)
	}
	notifyPass(ctx, &b, a.name, e)
	s.msg = strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	return s.load()
}

// ghTimeout is the longest one gh call may take.
const ghTimeout = 10 * time.Second

// gh runs gh in a card's workspace, whose branch is what names the card's PR.
func gh(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = dir, &out, &errOut, time.Second
	err := cmd.Run()
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay): // a browser it started holds the pipes
		return strings.TrimSpace(out.String()), nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("gh took more than %s", ghTimeout)
	}
	if said := strings.TrimSpace(errOut.String()); said != "" {
		return "", errors.New(firstLine(said))
	}
	return "", err
}

// lookupPR asks gh for the selected card's PR, once until the next action.
func (s *inbox) lookupPR() {
	row := s.rows[s.sel]
	if row.workspace == "" {
		return
	}
	p, ok := s.prs[row.item.Card]
	if !ok {
		url, err := gh(s.ctx, row.workspace, "pr", "view", "--json", "url", "--jq", ".url")
		switch {
		case err != nil:
			p.problem = "no PR link: " + err.Error()
		case url == "":
			p.problem = "no PR link: gh printed none"
		default:
			p.url = firstLine(url)
		}
		s.prs[row.item.Card] = p
	}
	if p.problem != "" {
		s.msg = []string{p.problem}
	}
}

func (s *inbox) openPR() {
	row := s.rows[s.sel]
	s.lookupPR()
	p := s.prs[row.item.Card]
	if p.url == "" {
		return
	}
	if _, err := gh(s.ctx, row.workspace, "pr", "view", "--web"); err != nil {
		s.msg = []string{"cannot open the PR: " + err.Error()}
		return
	}
	s.msg = []string{"opened " + p.url}
}

// clean removes the control characters but newline and tab, so that text from agents,
// people or gh cannot send escape sequences to the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// cut is one line of at most cols runes.
func cut(s string, cols int) string {
	s = strings.ReplaceAll(clean(firstLine(s)), "\t", " ")
	if utf8.RuneCountInString(s) <= cols {
		return s
	}
	return string([]rune(s)[:max(0, cols)])
}

// draw clears the screen and shows the list or the detail view, with prompt in place
// of the keys when there is one. Everything but the clear sequence goes through clean.
func (s *inbox) draw(prompt []string) {
	size := s.size()
	var below []string
	below = append(below, s.msg...)
	below = append(below, prompt...)
	var lines []string
	if s.detail {
		lines = s.detailLines(below, prompt == nil)
	} else {
		lines = s.listLines(size, below, prompt == nil)
	}
	fmt.Fprint(s.out, "\x1b[H\x1b[2J"+clean(strings.Join(lines, "\n")))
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
	height := size.rows - 1 - len(footer)
	for _, text := range slices.Concat(above, below) {
		for _, l := range strings.Split(text, "\n") {
			height -= 1 + max(0, utf8.RuneCountInString(l)-1)/max(1, size.cols)
		}
	}
	height = max(1, height)
	s.top = max(min(s.top, s.sel, len(all)-height), s.sel-height+1, 0)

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

// detailLines is what `berimbau card` prints and then, at the bottom so they stay on
// screen, what the person decides by.
func (s *inbox) detailLines(below []string, keys bool) []string {
	row := s.rows[s.sel]
	var b bytes.Buffer
	if row.item.Card != "" {
		cardText(&b, row.view, s.size().cols) // a Buffer takes every write
		b.WriteString("\n")
	}
	if row.question != "" {
		fmt.Fprintf(&b, "%s: %s\n", row.item.Kind, row.question)
	}
	if summary := lastSummary(row.view); summary != "" {
		fmt.Fprintf(&b, "last run: %s\n", summary)
	}
	if p := s.prs[row.item.Card]; p.url != "" {
		fmt.Fprintf(&b, "PR: %s\n", p.url)
	}
	lines := append([]string{strings.TrimRight(b.String(), "\n")}, below...)
	if keys {
		lines = append(lines, "", keyHelp(s.actions())+"esc back · q quit")
	}
	return lines
}

// rawMode makes f deliver each key as it is typed, with no echo and no signals, and
// returns what puts it back. SIGTERM and SIGHUP put it back before they end the process.
// A signal the process was started ignoring (SIGHUP under nohup) stays ignored: taking
// it would restore the terminal under a session that goes on.
func rawMode(f *os.File) (restore func(), err error) {
	fd := int(f.Fd())
	saved, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return nil, err
	}
	raw := *saved
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	raw.Iflag &^= unix.IXON
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	reset := func() { unix.IoctlSetTermios(fd, ioctlWriteTermios, saved) }

	signals, done := make(chan os.Signal, 1), make(chan struct{})
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(sig) {
			signal.Notify(signals, sig)
		}
	}
	go func() {
		select {
		case sig := <-signals:
			reset()
			signal.Reset(sig)
			syscall.Kill(os.Getpid(), sig.(syscall.Signal)) // die of it, as without us
		case <-done:
		}
	}()
	restore = func() {
		reset()
		signal.Stop(signals)
		close(done)
	}
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &raw); err != nil {
		restore()
		return nil, err
	}
	return restore, nil
}

func windowSize(f *os.File) winSize {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 || ws.Row == 0 {
		return winSize{80, 24}
	}
	return winSize{int(ws.Col), int(ws.Row)}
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

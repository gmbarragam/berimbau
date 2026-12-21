package cli

// What the front ends that read single keys share, `inbox -i` and the panel: the
// terminal, the keys, the rows, the prompts, the checked write and the PR lookup.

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
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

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

// inboxRow is one inbox item with what a session shows and decides it by.
type inboxRow struct {
	item      engine.InboxItem
	view      engine.View // the card with its records
	question  string      // item.Detail, or what the agent asked
	workspace string      // the card's directory in this checkout, "" when there is none
}

// newRow is the row of an item and its card. An item about the board has no card.
func newRow(e *engine.Engine, item engine.InboxItem, view engine.View) (inboxRow, error) {
	row := inboxRow{item: item, view: view, question: item.Detail}
	if item.Card == "" {
		return row, nil
	}
	if item.Reason == state.ReasonAgentNeedsHuman {
		row.question = lastSummary(view)
	}
	dir, err := e.Workspace(item.Card)
	if err != nil {
		return inboxRow{}, err
	}
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		row.workspace = dir
	}
	return row, nil
}

// prLookup is what gh said about a card's workspace: a URL, or why there is none.
type prLookup struct{ url, problem string }

// prKey names a row's PR: two boards can hold a card of the same id.
type prKey struct{ workspace, card string }

func prOf(row inboxRow) prKey { return prKey{row.workspace, row.item.Card} }

var errQuit = errors.New("quit")

// opener opens a board's engine again: the engine, why its board does not load, and why
// there is no engine.
type opener func() (*engine.Engine, error, error)

// session is what a front end on a terminal keeps between keys.
type session struct {
	ctx  context.Context // the command's, so what a session reads and writes is under it in a trace
	next func() (key, error)
	out  io.Writer
	size func() winSize // read at each redraw
	draw func(prompt []string)
	msg  []string
	prs  map[prKey]prLookup // until the next action
}

// offered is row as actionsFor sees it: once gh found no PR, the row has no workspace
// to ask about.
func (s *session) offered(row inboxRow) inboxRow {
	if p, ok := s.prs[prOf(row)]; ok && p.url == "" {
		row.workspace = ""
	}
	return row
}

// unavailable says that the key r does nothing on row, which is nil on no row.
func (s *session) unavailable(r rune, pr rune, row *inboxRow) {
	s.msg = []string{fmt.Sprintf("%c is not available here", r)}
	if r == pr && row != nil {
		if p := s.prs[prOf(*row)]; p.problem != "" {
			s.msg = append(s.msg, p.problem)
		}
	}
}

// confirmed asks y/N first: one stray key must not decide a gate or kill a run. name is
// the action's.
func (s *session) confirmed(row inboxRow, name string) (bool, error) {
	s.draw([]string{fmt.Sprintf("%s %q at step %s? [y/N]", name, firstLine(row.item.Title), row.item.Step)})
	k, err := s.next()
	switch {
	case err != nil:
		return false, err
	case k.code == keyCtrlC:
		return false, errQuit
	case k.code != keyRune || k.r != 'y' && k.r != 'Y':
		s.msg = []string{name + " not confirmed"}
		return false, nil
	}
	return true, nil
}

// edit reads a text of any number of lines under heading: Ctrl-D sends it and Esc
// cancels.
func (s *session) edit(heading string) (text string, send bool, err error) {
	var buf []rune
	for {
		s.draw([]string{heading + " (enter: new line, ctrl-d: send, esc: cancel)", string(buf)})
		k, err := s.next()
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

// reason asks why row's card goes back. send is false when there is nothing to write,
// and the message says why.
func (s *session) reason(row inboxRow) (text string, send bool, err error) {
	text, send, err = s.edit(fmt.Sprintf("back %q: why?", firstLine(row.item.Title)))
	switch {
	case err != nil:
		return "", false, err
	case !send:
		s.msg = []string{"back cancelled"}
	case strings.TrimSpace(text) == "":
		s.msg = []string{"a reason is required"}
		send = false
	}
	return text, send, nil
}

// write runs the command name as typed, on the engine open gives, unless row's card
// changed since the row was drawn, then runs the notifier pass. label is what the
// person pressed; row is nil for a command with no card to compare. What the command
// said is the message.
func (s *session) write(open opener, row *inboxRow, label, name string, a call) error {
	ctx := s.ctx
	e, boardErr, err := open()
	if err != nil {
		return err
	}
	if row != nil {
		now, err := e.Card(ctx, row.item.Card)
		if err != nil {
			return err
		}
		if now.Card.Head != row.view.Card.Head {
			clear(s.prs)
			s.msg = []string{fmt.Sprintf("card %s changed since it was listed: nothing was written, look again", row.item.Card)}
			return nil
		}
	}
	clear(s.prs)
	cmd := commands[name]
	if cmd.board && boardErr != nil {
		s.msg = []string{fmt.Sprintf("%s needs the board: %v", label, boardErr)}
		return nil
	}
	var b bytes.Buffer
	out, err := cmd.run(ctx, e, a)
	if err == nil {
		err = render(&b, out, false)
	}
	if err != nil {
		fmt.Fprintf(&b, "berimbau %s: %v\n", label, err)
	}
	notifyPass(ctx, &b, label, e)
	s.msg = strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	return nil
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

// lookupPR asks gh for row's PR, once until the next action.
func (s *session) lookupPR(row inboxRow) {
	if row.workspace == "" {
		return
	}
	p, ok := s.prs[prOf(row)]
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
		s.prs[prOf(row)] = p
	}
	if p.problem != "" {
		s.msg = []string{p.problem}
	}
}

func (s *session) openPR(row inboxRow) {
	s.lookupPR(row)
	p := s.prs[prOf(row)]
	if p.url == "" {
		return
	}
	if _, err := gh(s.ctx, row.workspace, "pr", "view", "--web"); err != nil {
		s.msg = []string{"cannot open the PR: " + err.Error()}
		return
	}
	s.msg = []string{"opened " + p.url}
}

// detailText is what `berimbau card` prints and then, at the bottom so they stay on
// screen, what the person decides by.
func (s *session) detailText(row inboxRow) string {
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
	if p := s.prs[prOf(row)]; p.url != "" {
		fmt.Fprintf(&b, "PR: %s\n", p.url)
	}
	return strings.TrimRight(b.String(), "\n")
}

// show clears the screen and writes lines. Everything but the clear sequence goes
// through clean.
func (s *session) show(lines []string) {
	fmt.Fprint(s.out, "\x1b[H\x1b[2J"+clean(strings.Join(lines, "\n")))
}

// room is the lines of height left after texts, a long one of which wraps at cols.
func room(height, cols int, texts []string) int {
	for _, text := range texts {
		for _, l := range strings.Split(text, "\n") {
			height -= 1 + max(0, utf8.RuneCountInString(l)-1)/max(1, cols)
		}
	}
	return max(1, height)
}

// scroll is the first of n lines shown in height, from top, so that sel is among them.
func scroll(top, sel, n, height int) int {
	return max(min(top, sel, n-height), sel-height+1, 0)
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

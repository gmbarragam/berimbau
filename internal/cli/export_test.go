package cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
	"berimbau/internal/notify"
)

// CompatRoot and CompatDirs are compat_surface_test.go's, for the external tests.
const CompatRoot = compatRoot

var CompatDirs = compatDirs

// SetPause replaces the watch's sleep with f until restore is called.
func SetPause(f func(context.Context, time.Duration)) (restore func()) {
	old := pause
	pause = func(ctx context.Context, d time.Duration, _ int64) { f(ctx, d) }
	return func() { pause = old }
}

// ServeLoop is serve's loop on any registry and any tick.
func ServeLoop(ctx context.Context, interval time.Duration, once bool,
	load func() (*boards.Registry, error), tickBoard func(boards.Board) error,
	sleep func(context.Context, time.Duration), stderr io.Writer) int {
	return serveLoop(ctx, interval, once, load, func(_ context.Context, b boards.Board) error { return tickBoard(b) }, sleep, stderr)
}

// FetchDue is serve's fetch schedule on the clock now.
func FetchDue(now func() time.Time) func(board string) bool { return (&fetchClock{now: now}).due }

// OpenChecked is openChecked.
func OpenChecked(root, configPath string, newRepo NewRepo, fill bool) (*engine.Engine, error) {
	return openChecked(root, configPath, newRepo, fill)
}

// SetGOOS replaces the platform service sees until restore is called.
func SetGOOS(name string) (restore func()) {
	old := goos
	goos = name
	return func() { goos = old }
}

// SetUninstallHooks replaces the running binary's path and the terminal test uninstall
// uses until restore is called.
func SetUninstallHooks(exe string, terminal func(any) bool) (restore func()) {
	oe, ot := executablePath, askable
	executablePath = func() (string, error) { return exe, nil }
	askable = terminal
	return func() { executablePath, askable = oe, ot }
}

// GuideService is the service step of the guided init on any reader and writer.
func GuideService(in io.Reader, out io.Writer) error {
	return guide{in: bufio.NewReader(in), out: out}.service(context.Background())
}

// GuideBoard is the guide's questions on any reader and writer, then the board init
// writes for the answers.
func GuideBoard(in *bufio.Reader, out io.Writer, dir string) error {
	g := guide{in: in, out: out}
	o, err := g.questions(context.Background(), dir, "", initOptions{runner: "claude"})
	if err != nil {
		return err
	}
	o.base = "main"
	_, _, err = writeBoard(context.Background(), dir, "", o, out, g.notifier)
	return err
}

// TrialSkip is why the guided init runs no trial card with the config at path.
func TrialSkip(path string) string { return trialSkip(path) }

// InboxSession is `inbox -i` after its terminal checks, on any reader and writer.
func InboxSession(in io.Reader, out, stderr io.Writer, cols, rows int, newRepo NewRepo) int {
	return inboxSession(context.Background(), in, out, stderr, func() winSize { return winSize{cols, rows} },
		func() (*engine.Engine, error, error) { return open(newRepo) })
}

// PanelSession is the panel after its terminal checks, on any reader and writer, read
// again at each tick.
func PanelSession(in io.Reader, out, stderr io.Writer, cols, rows int, tick <-chan time.Time, newRepo NewRepo) int {
	return panelSession(context.Background(), in, out, stderr, func() winSize { return winSize{cols, rows} }, tick, newRepo)
}

// Actions is the keys actionsFor offers, in order.
func Actions(kind string, view engine.View, workspace, me string, boardOK bool) string {
	var b strings.Builder
	for _, a := range actionsFor(inboxRow{item: engine.InboxItem{Kind: kind}, view: view, workspace: workspace}, me, boardOK) {
		b.WriteRune(a.key)
	}
	return b.String()
}

// Picker is a picker of the guided init, each option labelled with its value.
type Picker struct{ p picker }

// NewPicker is a picker with the cursor on the default. hints is one per value, or none.
func NewPicker(question, why string, def int, values, hints []string) Picker {
	p := picker{question: question, why: why, cursor: def, def: def}
	for i, v := range values {
		o := option{value: v, label: v}
		if hints != nil {
			o.hint = hints[i]
		}
		p.options = append(p.options, o)
	}
	return Picker{p}
}

// Press presses the keys that input holds, and says what the last one did: "" for
// nothing, "cancelled" or "done: <value>".
func (p Picker) Press(input string) (Picker, string) {
	br, said := bufio.NewReader(strings.NewReader(input)), ""
	for {
		k, err := readKey(br)
		if err != nil {
			return p, said
		}
		var result pickResult
		p.p, result = p.p.press(k)
		switch result {
		case pickNone:
			said = ""
		case pickDone:
			said = "done: " + p.p.options[p.p.cursor].value
		case pickCancelled:
			said = "cancelled"
		}
	}
}

// View is the picker's lines at width.
func (p Picker) View(width int) []string { return p.p.view(width) }

// Guide is the guided init's asking.
type Guide struct{ g guide }

// NewGuide is the guide init makes on stdin and stdout.
func NewGuide(stdin io.Reader, stdout io.Writer) Guide { return Guide{newGuide(stdin, stdout)} }

// NewListGuide is a guide that shows lists on tty, reads its keys from in and draws on out.
func NewListGuide(tty *os.File, in io.Reader, out io.Writer) Guide {
	return Guide{guide{in: bufio.NewReader(in), out: out, tty: tty, width: func() int { return 80 }}}
}

// Choose asks for one of values, with no hints.
func (g Guide) Choose(question, def, why string, values ...string) (string, error) {
	var options []option
	for _, v := range values {
		options = append(options, option{value: v, label: v})
	}
	return g.g.choose(question, def, why, options)
}

// Confirm asks a yes or no question.
func (g Guide) Confirm(question string, def bool) (bool, error) { return g.g.confirm(question, def) }

// ErrNoAnswer is the error of a question nobody answered.
var ErrNoAnswer = errNoAnswer

// The test binary is what os.Executable returns here: no test runs it again as the
// check for a newer release, unless it sets its own spawn (SetUpdateHooks).
func init() { spawnUpdateCheck = func() error { return nil } }

// SetUpdateHooks replaces the terminal test and the start of the check for a newer
// release until restore is called. spawn gets `__update-check`'s work to run.
func SetUpdateHooks(terminal func(any) bool, spawn func(check func()) error) (restore func()) {
	oldAskable, oldSpawn := askable, spawnUpdateCheck
	askable = terminal
	spawnUpdateCheck = func() error { return spawn(func() { updateCheck(context.Background()) }) }
	return func() { askable, spawnUpdateCheck = oldAskable, oldSpawn }
}

// No test of this package finds a program that shows notifications, unless it asks to
// (SetDesktop): none may show a real one.
func init() { desktop = func(string) (string, bool) { return "", false } }

// GuidedConfig is the guided init's part in config.toml, its questions answered by stdin.
func GuidedConfig(project string, stdin io.Reader, stdout io.Writer) (string, error) {
	return initConfig(project, "none", newGuide(stdin, stdout).notifier)
}

// SetDesktop finds the desktop programs as the binary does, on the test's PATH.
func SetDesktop() (restore func()) {
	old := desktop
	desktop = notify.Desktop
	return func() { desktop = old }
}

// Keys decodes everything in r into names.
func Keys(r io.Reader) []string {
	br := bufio.NewReader(r)
	var out []string
	for {
		k, err := readKey(br)
		if err != nil {
			return out
		}
		if k.code == keyRune {
			out = append(out, string(k.r))
			continue
		}
		out = append(out, map[keyCode]string{keyUp: "up", keyDown: "down", keyEnter: "enter", keyEsc: "esc",
			keyBackspace: "backspace", keyCtrlC: "ctrl-c", keyCtrlD: "ctrl-d", keyIgnore: "ignore"}[k.code])
	}
}

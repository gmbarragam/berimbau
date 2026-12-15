package cli

import (
	"bufio"
	"context"
	"io"
	"strings"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/engine"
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
	return serveLoop(ctx, interval, once, load, tickBoard, sleep, stderr)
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
	o, err := guide{in: in, out: out}.questions(dir, "", initOptions{runner: "claude"})
	if err != nil {
		return err
	}
	o.base = "main"
	_, _, err = writeBoard(dir, "", o, out)
	return err
}

// TrialSkip is why the guided init runs no trial card with the config at path.
func TrialSkip(path string) string { return trialSkip(path) }

// InboxSession is `inbox -i` after its terminal checks, on any reader and writer.
func InboxSession(in io.Reader, out, stderr io.Writer, cols, rows int, newRepo NewRepo) int {
	return inboxSession(in, out, stderr, func() winSize { return winSize{cols, rows} },
		func() (*engine.Engine, error, error) { return open(newRepo) })
}

// Actions is the keys actionsFor offers, in order.
func Actions(kind string, view engine.View, workspace, me string, boardOK bool) string {
	var b strings.Builder
	for _, a := range actionsFor(inboxRow{item: engine.InboxItem{Kind: kind}, view: view, workspace: workspace}, me, boardOK) {
		b.WriteRune(a.key)
	}
	return b.String()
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

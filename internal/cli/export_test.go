package cli

import (
	"bufio"
	"context"
	"io"
	"strings"
	"time"

	"berimbau/internal/engine"
)

// SetPause replaces the watch's sleep with f until restore is called.
func SetPause(f func(context.Context, time.Duration)) (restore func()) {
	old := pause
	pause = f
	return func() { pause = old }
}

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

// Package machine holds what every board on one machine shares through files: the
// launch lock and the wake file in the state directory. It does not import the engine.
//
// The wake file is a hint to serve and tick --watch and never state: its mtime says that
// some command wrote an event or freed the project lock, so they tick now instead of after
// their interval.
package machine

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"berimbau/internal/store"
)

// pollEvery is how often Sleep looks at the wake file.
const pollEvery = 100 * time.Millisecond

// StateDir is $XDG_STATE_HOME/berimbau, else $HOME/.local/state/berimbau.
func StateDir() (string, error) {
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "berimbau"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "berimbau"), nil
}

// LockPath is the machine's launch lock.
func LockPath() (string, error) { return stateFile("launch.lock") }

// WakePath is the wake file.
func WakePath() (string, error) { return stateFile("wake") }

func stateFile(name string) (string, error) {
	dir, err := StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// Wake makes the wake file's mtime now, creating it and its directory. Callers ignore
// the error: a hint is never state.
func Wake() error {
	path, err := WakePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(path, now, now); err == nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// WakeStamp is the wake file's mtime in ns, 0 when there is none. Compare it only for
// equality, never order it: it is wall clock and can step back. Two wakes could in theory
// leave the same mtime (a coarse filesystem clock, or a clock stepped back onto the same
// value). A Sleep holding that stamp as seen then misses the hint and returns after its
// interval d, and the caller's next pass reads the store as usual: the cost is at most one
// interval of delay, and no event is lost.
func WakeStamp() int64 {
	path, err := WakePath()
	if err != nil {
		return 0
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.ModTime().UnixNano()
}

// Sleep returns when ctx is done, after d, or when the wake file's stamp differs from
// seen, the value the caller read before its pass.
func Sleep(ctx context.Context, d time.Duration, seen int64) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		if WakeStamp() != seen {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			return
		case <-tick.C:
		}
	}
}

// Waking is Pages that touches the wake file after each successful Create. Every event,
// claim and flow-version page is created through Pages, so this covers every command
// that writes an event.
type Waking struct{ store.Pages }

// Wakes is p behind Waking, keeping p's Stamp when it has one.
func Wakes(p store.Pages) store.Pages { return store.Forward(Waking{Pages: p}, p) }

func (w Waking) Create(ctx context.Context, p store.NewPage) error {
	if err := w.Pages.Create(ctx, p); err != nil {
		return err
	}
	_ = Wake()
	return nil
}

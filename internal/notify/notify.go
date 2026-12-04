// Package notify is what a notifier pass needs besides the events (design §13.7): the
// checkout's cursor of delivered events, running one notifier, and its failure log.
// The engine picks the events and applies each notifier's filter.
package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"berimbau/internal/config"
	"berimbau/internal/ids"
	"berimbau/internal/proc"
)

// Window is how far behind the high-water id an event may be minted and still be
// delivered: a machine with a slow clock writes ids from the past.
const Window = 24 * time.Hour

// Grace is how long a notifier that timed out has between TERM and KILL.
const Grace = time.Second

const cursorFile = "cursor.json"

// Cursor is what this checkout has delivered: every id in the window that it handed,
// or decided not to hand, to its notifiers.
type Cursor struct {
	HighWater string   `json:"high_water"` // the greatest id delivered
	Delivered []string `json:"delivered"`  // sorted; ids minted after HighWater − Window
}

// Read reads dir's cursor. found is false when there is none: the first pass.
func Read(dir string) (c Cursor, found bool, err error) {
	data, err := os.ReadFile(filepath.Join(dir, cursorFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Cursor{}, false, nil
	}
	if err != nil {
		return Cursor{}, false, err
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return Cursor{}, false, fmt.Errorf("notify: %s: %w", filepath.Join(dir, cursorFile), err)
	}
	slices.Sort(c.Delivered)
	return c, true, nil
}

// Write replaces dir's cursor with c, through a temp file and a rename.
func (c Cursor) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, cursorFile+".*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, cursorFile))
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Remove deletes dir's cursor, so the next pass is a first pass again.
func Remove(dir string) error {
	err := os.Remove(filepath.Join(dir, cursorFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Due reports whether id is still to be delivered: minted after HighWater − Window,
// and not delivered.
func (c Cursor) Due(id string) bool {
	_, done := slices.BinarySearch(c.Delivered, id)
	return !done && id > c.floor()
}

// Mark records id as delivered and forgets the ids that left the window.
func (c *Cursor) Mark(id string) {
	if i, done := slices.BinarySearch(c.Delivered, id); !done {
		c.Delivered = slices.Insert(c.Delivered, i, id)
	}
	c.HighWater = max(c.HighWater, id)
	i, found := slices.BinarySearch(c.Delivered, c.floor())
	if found {
		i++
	}
	c.Delivered = slices.Delete(c.Delivered, 0, i)
}

// floor is the greatest id minted at HighWater − Window: ids in the window sort above
// it. An id sorts by the millisecond it was minted at.
func (c Cursor) floor() string {
	hw, err := ids.Time(c.HighWater)
	if err != nil {
		return ""
	}
	return ids.Last(hw.Add(-Window))
}

// Run runs n with stdin as its standard input, in a process group of its own and an
// environment of PATH, HOME, BERIMBAU_NOTIFIER and the names n passes through. Past
// n.Timeout the group gets TERM, then KILL after Grace. The error says why the
// notifier failed: it could not start, it exited non-zero, or it timed out.
func Run(n config.Notifier, stdin []byte) error {
	cmd := &exec.Cmd{
		Path:        n.Argv[0],
		Args:        n.Argv,
		Env:         Env(n),
		Stdin:       bytes.NewReader(stdin),
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
		WaitDelay:   Grace,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(n.Timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
	}
	var sys proc.OS
	pgid := cmd.Process.Pid
	sys.SignalGroup(pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(Grace):
		sys.SignalGroup(pgid, syscall.SIGKILL)
		<-done
	}
	sys.SignalGroup(pgid, syscall.SIGKILL) // what the leader left behind
	return fmt.Errorf("timed out after %s", n.Timeout)
}

// Env is the environment a notifier runs with.
func Env(n config.Notifier) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "BERIMBAU_NOTIFIER=" + n.Name}
	set := map[string]bool{"PATH": true, "HOME": true, "BERIMBAU_NOTIFIER": true}
	for _, name := range n.Env {
		if v, ok := os.LookupEnv(name); ok && !set[name] {
			env, set[name] = append(env, name+"="+v), true
		}
	}
	return env
}

// LogPath is where a notifier's failures go.
func LogPath(dir, name string) string { return filepath.Join(dir, name+".log") }

// LogFailure appends one line about a failed delivery to the notifier's log.
func LogFailure(dir, name string, at time.Time, eventID string, failure error) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(LogPath(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s %s %v\n", at.UTC().Format(time.RFC3339), eventID, failure)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

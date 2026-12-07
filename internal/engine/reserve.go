package engine

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// waitingName is the file that says since when a card has been short of room in this
// checkout. Capacity is a checkout's, so the wait is too: no event records it.
const waitingName = "waiting-since"

// waitingSince is when card first found no room here. A missing, empty or unparseable
// file means it is not waiting.
func waitingSince(runs, card string) (time.Time, bool) {
	data, err := os.ReadFile(filepath.Join(runs, card, waitingName))
	if err != nil {
		return time.Time{}, false
	}
	since, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	return since, err == nil
}

// recordWaiting returns since when card waits, now when this is the first time. A
// recorded time after now is replaced: it would never come of age.
func recordWaiting(runs, card string, now time.Time) (time.Time, error) {
	if since, ok := waitingSince(runs, card); ok && !since.After(now) {
		return since, nil
	}
	dir := filepath.Join(runs, card)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return time.Time{}, err
	}
	return now, writeFileAtomic(filepath.Join(dir, waitingName), []byte(now.UTC().Format(time.RFC3339Nano)+"\n"))
}

func clearWaiting(runs, card string) error {
	err := os.Remove(filepath.Join(runs, card, waitingName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// reserves reports whether a card waiting since then holds newer cards back, given
// config reserve_after.
func reserves(since, now time.Time, after *time.Duration) bool {
	return after != nil && now.Sub(since) >= *after
}

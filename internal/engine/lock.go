package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var errLockHeld = errors.New("the project lock is held")

// lock takes the project lock, a flock on runs/.lock, waiting up to wait for whoever holds it.
// The returned func releases it with LOCK_UN before closing: a child forked by
// another goroutine holds a copy of this fd until its exec, and Close alone would
// leave the lock held through that copy.
func lock(path string, wait time.Duration) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		case !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR):
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", path, err)
		case !time.Now().Before(deadline):
			f.Close()
			return nil, fmt.Errorf("another berimbau command or tick held %s for %s; try again: %w", path, wait, errLockHeld)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

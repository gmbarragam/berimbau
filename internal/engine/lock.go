package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"berimbau/internal/spantrace"
)

var errLockHeld = errors.New("the project lock is held")

// errLockLost is why a tick stops: it dropped its locks to wait and another command or
// tick holds one of them now.
var errLockLost = errors.New("a lock was taken while the tick waited")

// heldLocks is the project lock and the machine lock, taken together in that order, that a
// tick works under. A tick drops both to wait for a check and takes them again with no
// wait. The zero value holds nothing.
type heldLocks struct {
	e                         *Engine
	unlockProject, unlockMach func()
	since                     time.Time     // when both were taken
	longest                   time.Duration // the longest stretch both were held
}

// acquire takes the project lock and then, when the engine has a machine, the machine
// lock, neither with a wait: errLockHeld says one is held by someone else.
func (e *Engine) acquire(ctx context.Context) (*heldLocks, error) {
	h := &heldLocks{e: e}
	if err := h.reacquire(ctx, machineLockWait); err != nil {
		return nil, err
	}
	return h, nil
}

// machineLockWait is how long a tick waits for the machine lock once it holds the
// project lock. Boards of one serve tick at the same time and share that lock, which a
// tick holds only to count the other boards and launch (never for a hook or a check
// wait), so a short wait lets them take turns instead of ending each other's tick Busy.
// The project lock is never waited for.
const machineLockWait = 2 * time.Second

// reacquire takes both locks, project first, the project lock with wait 0 and the
// machine lock with machineWait. It skips a lock it holds. A check wait (waitCheck) passes
// 0 as before; the start of a tick and the end of a hook pass machineLockWait.
func (h *heldLocks) reacquire(ctx context.Context, machineWait time.Duration) error {
	if h.unlockProject == nil {
		unlock, err := h.e.lock(ctx, 0)
		if err != nil {
			return err
		}
		h.unlockProject = unlock
	}
	if m := h.e.d.Machine; m != nil && h.unlockMach == nil {
		unlock, err := lock(ctx, machineLock, m.LockPath, machineWait)
		if err != nil {
			h.release()
			return err
		}
		h.unlockMach = unlock
	}
	h.since = time.Now()
	return nil
}

// release drops what is held, the machine lock first. Calling it again does nothing.
func (h *heldLocks) release() {
	if h.unlockProject != nil && !h.since.IsZero() {
		h.longest = max(h.longest, time.Since(h.since))
		h.since = time.Time{}
	}
	if h.unlockMach != nil {
		h.unlockMach()
		h.unlockMach = nil
	}
	if h.unlockProject != nil {
		h.unlockProject()
		h.unlockProject = nil
	}
}

// lock takes the project lock, a flock on runs/.lock, waiting up to wait for whoever holds it.
// The returned func releases it with LOCK_UN before closing: a child forked by
// another goroutine holds a copy of this fd until its exec, and Close alone would
// leave the lock held through that copy.
//
// kind says which lock it is, for the trace: the wait is a span of its own, then the time
// the lock is held until the returned func runs.
func lock(ctx context.Context, kind lockKind, path string, wait time.Duration) (func(), error) {
	_, waitSpan := spantrace.Start(ctx, kind.wait)
	defer waitSpan.End()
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
			waitSpan.End()
			_, held := spantrace.Start(ctx, kind.held)
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
				held.End()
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

// lockKind names the spans of one kind of lock; a lock's kind is in the name, never its path.
type lockKind struct{ wait, held spantrace.Name }

var (
	projectLock = lockKind{spantrace.LockWaitProject, spantrace.LockHeldProject}
	machineLock = lockKind{spantrace.LockWaitMachine, spantrace.LockHeldMachine}
	hookLock    = lockKind{spantrace.LockWaitHook, spantrace.LockHeldHook}
	notifyLock  = lockKind{spantrace.LockWaitNotify, spantrace.LockHeldNotify}
)

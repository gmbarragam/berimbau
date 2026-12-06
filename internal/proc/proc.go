// Package proc identifies processes across restarts and signals agent groups
// without hitting a process that reused a pid.
package proc

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"berimbau/internal/event"
)

// Procs is the process table as liveness and group signalling see it.
type Procs interface {
	// Token returns the start token of pid. A zombie still has its token but is not
	// alive; a missing process has neither.
	Token(pid int) (token string, alive bool)
	SignalGroup(pgid int, sig syscall.Signal) error
	GroupAlive(pgid int) bool
}

// OS is the real process table.
type OS struct{}

func (OS) Token(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	return token(pid)
}

// SignalGroup refuses pgid 0 and 1: kill(-0) is the caller's own group and
// kill(-1) is every process the caller may signal.
func (OS) SignalGroup(pgid int, sig syscall.Signal) error {
	if pgid <= 1 {
		return fmt.Errorf("proc: refusing to signal group %d", pgid)
	}
	return syscall.Kill(-pgid, sig)
}

func (OS) GroupAlive(pgid int) bool { return pgid > 1 && syscall.Kill(-pgid, 0) == nil }

// Self is the calling process's id.
func Self() event.ProcID {
	pid := os.Getpid()
	tok, _ := OS{}.Token(pid)
	return event.ProcID{PID: pid, Start: tok}
}

// Alive reports whether the process id names is running and is the same process
// (same start token), not a later one that reused the pid.
func Alive(p Procs, id event.ProcID) bool {
	tok, alive := p.Token(id.PID)
	return alive && id.Start != "" && tok == id.Start
}

// KillGroup sends sig to the process group led by leader, and reports whether it
// sent it. The group is signalled only while it is alive and its pid is either free
// (only remnants of the group are left, and the kernel does not hand out a pid that
// is still a group id) or still held by leader itself. A pid held by any other
// process means the group is gone and the pid was reused.
func KillGroup(p Procs, leader event.ProcID, sig syscall.Signal) (bool, error) {
	pgid := leader.PID
	if pgid <= 1 || leader.Start == "" || !p.GroupAlive(pgid) {
		return false, nil
	}
	if tok, _ := p.Token(pgid); tok != "" && tok != leader.Start {
		return false, nil
	}
	if err := p.SignalGroup(pgid, sig); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

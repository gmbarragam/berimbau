package proc

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// RunGroup runs cmd in a process group of its own and waits for it. Past timeout the
// group gets TERM, then KILL after grace. The error says why cmd failed: it could not
// start, it exited non-zero, or it timed out.
func RunGroup(cmd *exec.Cmd, timeout, grace time.Duration) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = grace
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
	}
	var sys OS
	pgid := cmd.Process.Pid
	sys.SignalGroup(pgid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(grace):
		sys.SignalGroup(pgid, syscall.SIGKILL)
		<-done
	}
	sys.SignalGroup(pgid, syscall.SIGKILL) // what the leader left behind
	return fmt.Errorf("timed out after %s", timeout)
}

package main

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// startGroup starts a command as the leader of its own group.
func startGroup(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestWaitGroupGoneReturnsTrueForDeadGroup(t *testing.T) {
	cmd := startGroup(t, "sleep", "30")
	pgid := cmd.Process.Pid
	syscall.Kill(-pgid, syscall.SIGKILL)
	cmd.Wait()
	start := time.Now()
	if !waitGroupGone(pgid, 5*time.Second) {
		t.Fatal("dead group reported still there")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %s", d)
	}
}

func TestWaitGroupGoneReturnsTrueForUnknownGroup(t *testing.T) {
	cmd := startGroup(t, "true")
	cmd.Wait()
	start := time.Now()
	if !waitGroupGone(cmd.Process.Pid, 5*time.Second) {
		t.Fatal("unknown group reported still there")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %s, want at once", d)
	}
}

func TestWaitGroupGoneTimesOutOnLiveGroup(t *testing.T) {
	cmd := startGroup(t, "sleep", "30")
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	start := time.Now()
	if waitGroupGone(cmd.Process.Pid, 200*time.Millisecond) {
		t.Fatal("live group reported gone")
	}
	if d := time.Since(start); d < 190*time.Millisecond || d > 2*time.Second {
		t.Errorf("returned after %s, want about 200ms", d)
	}
}

func TestWaitGroupGoneSeesLateExit(t *testing.T) {
	cmd := startGroup(t, "sleep", "0.1")
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	if !waitGroupGone(cmd.Process.Pid, 5*time.Second) {
		t.Fatal("group that exited late reported still there")
	}
	<-done
}

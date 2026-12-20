//go:build linux

package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestStatParsesCommWithSpaces(t *testing.T) {
	line := "123 (a b) c) S 1 456 789 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 5000 77 rest"
	pg, rss, ok := parseStat(line)
	if !ok || pg != 456 || rss != 77 {
		t.Errorf("got %d %d %v", pg, rss, ok)
	}
	if _, _, ok := parseStat("garbage"); ok {
		t.Error("garbage parsed")
	}
}

func TestGroupRSS(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	// A process that has just started may still report no resident page.
	got, err := groupRSS(pgid)
	for deadline := time.Now().Add(4 * time.Second); err == nil && got == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
		got, err = groupRSS(pgid)
	}
	if err != nil || got <= 0 {
		t.Errorf("live group: %d, %v", got, err)
	}
	syscall.Kill(-pgid, syscall.SIGKILL)
	cmd.Wait()
	if got, err := groupRSS(pgid); err != nil || got != 0 {
		t.Errorf("gone group: %d, %v", got, err)
	}
	if got, err := groupRSS(os.Getpid() + 4_000_000); err != nil || got != 0 {
		t.Errorf("never existed: %d, %v", got, err)
	}
}

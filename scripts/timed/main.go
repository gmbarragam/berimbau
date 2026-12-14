// Command timed runs a command and prints its exit code, wall and CPU time, for the shell of an
// agent that refuses `time`, `/usr/bin/time` and `nice VAR=x cmd`. With --ref it first runs
// the same command in a throwaway worktree of a git ref, so "before and after" is one call.
//
// usage: go run ./scripts/timed [--nice] [--ref <git-ref>] -- <command...>
//
//	--nice        run the command as `nice -n 19 <command...>` (no VAR=x assignments)
//	--ref <ref>   run first in a detached worktree of <ref>, then in the current directory
//
// It prints "timed: ref <ref>" / "timed: tree" before each run and, after the command's
// own output, "timed: exit <code>, <wall> s, <cpu> s cpu", where cpu is the user and system
// time of the command and of the children it waited for. It exits with the code of the last
// run (the current directory's). Exit 2: usage error or unknown ref.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

const usage = "usage: go run ./scripts/timed [--nice] [--ref <git-ref>] -- <command...>"

func main() { os.Exit(run(os.Args[1:])) }

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	return 2
}

func run(args []string) int {
	nice := false
	ref := ""
	for len(args) > 0 && args[0] != "--" {
		switch args[0] {
		case "--nice":
			nice = true
			args = args[1:]
		case "--ref":
			if len(args) < 2 {
				return fail("%s", usage)
			}
			ref = args[1]
			args = args[2:]
		default:
			return fail("%s", usage)
		}
	}
	if len(args) < 2 {
		return fail("%s", usage)
	}
	command := args[1:]
	if nice {
		command = append([]string{"nice", "-n", "19"}, command...)
	}

	if ref != "" {
		if err := exec.Command("git", "rev-parse", "--verify", ref+"^{commit}").Run(); err != nil {
			return fail("timed: unknown git ref: %s", ref)
		}
		dir, err := os.MkdirTemp("", "timed-")
		if err != nil {
			return fail("timed: %v", err)
		}
		tree := filepath.Join(dir, "tree")
		cleanup := func() {
			_ = exec.Command("git", "worktree", "remove", "--force", tree).Run()
			_ = os.RemoveAll(dir)
			_ = exec.Command("git", "worktree", "prune").Run()
		}
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		go func() {
			s := <-sig
			cleanup()
			if s == syscall.SIGTERM {
				os.Exit(143)
			}
			os.Exit(130)
		}()
		if err := exec.Command("git", "worktree", "add", "--detach", tree, ref).Run(); err != nil {
			cleanup()
			return fail("timed: cannot add a worktree for %s", ref)
		}
		fmt.Printf("timed: ref %s\n", ref)
		runIn(tree, command)
		cleanup()
		fmt.Println("timed: tree")
	}
	return runIn("", command)
}

// runIn runs the command in dir ("" is the current directory), prints the timed line and
// returns the command's exit code.
func runIn(dir string, command []string) int {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	start := time.Now()
	err := cmd.Run()
	secs := time.Since(start).Seconds()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else {
			fmt.Fprintf(os.Stderr, "timed: %v\n", err)
			code = 127
		}
	}
	var cpu time.Duration
	if s := cmd.ProcessState; s != nil { // nil when the command did not start
		cpu = s.UserTime() + s.SystemTime()
	}
	fmt.Printf("timed: exit %d, %.1f s, %.1f s cpu\n", code, secs, cpu.Seconds())
	return code
}

// Package supervise runs one agent or check as a detached process that leaves its
// result in the run directory. It holds no store, key or board.
package supervise

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
)

// readyEnv names the fd on which Launch waits for EOF. Main closes it once
// proc.json exists.
const readyEnv = "BERIMBAU_READY_FD"

const handshake = 5 * time.Second

// Launch writes spec.json and starts `self... dir` as a supervisor in its own
// session, then returns the supervisor's proc.json. It does not wait for the run.
func Launch(self []string, dir string, s contract.Spec) (contract.Proc, error) {
	if len(self) == 0 {
		return contract.Proc{}, errors.New("supervise: empty supervisor command")
	}
	if err := contract.WriteSpec(dir, s); err != nil {
		return contract.Proc{}, err
	}
	logf, err := os.OpenFile(filepath.Join(dir, contract.SupervisorLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return contract.Proc{}, err
	}
	defer logf.Close()
	r, w, err := os.Pipe()
	if err != nil {
		return contract.Proc{}, err
	}
	defer r.Close()

	cmd := exec.Command(self[0], append(slices.Clone(self[1:]), dir)...)
	cmd.Env = append(os.Environ(), readyEnv+"=3")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return contract.Proc{}, fmt.Errorf("supervise: start supervisor: %w", err)
	}
	go cmd.Wait()

	r.SetReadDeadline(time.Now().Add(handshake))
	io.Copy(io.Discard, r)
	p, err := contract.ReadProc(dir)
	if err != nil {
		return contract.Proc{}, fmt.Errorf("supervise: supervisor started nothing in %s (see %s): %w", dir, contract.SupervisorLog, err)
	}
	return p, nil
}

// Main is the supervisor (`berimbau __run <dir>`). It returns 0 once exit.json is
// written, and 1 when it started nothing: LaunchBy has passed, another supervisor
// owns the directory, or the directory is unreadable.
func Main(dir string) int {
	var ready *os.File
	if fd, err := strconv.Atoi(os.Getenv(readyEnv)); err == nil {
		syscall.CloseOnExec(fd)
		ready = os.NewFile(uintptr(fd), "ready")
		defer ready.Close()
	}
	logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, "supervise: "+format+"\n", a...) }

	s, err := contract.ReadSpec(dir)
	if err != nil {
		logf("%v", err)
		return 1
	}
	if s.LaunchByMono.IsZero() { // a spec.json from a binary before launch_by_mono: the wall clock decides
		if !time.Now().Before(s.LaunchBy.WallClock()) {
			logf("launch_by %s has passed; starting nothing", s.LaunchBy.Format(time.RFC3339Nano))
			return 1
		}
	} else if now, err := proc.Now(); err != nil || s.LaunchByMono.Reached(now) {
		logf("launch_by_mono %+v has passed (now %+v, %v); starting nothing", s.LaunchByMono, now, err)
		return 1
	}
	lock, err := os.OpenFile(filepath.Join(dir, contract.SupervisorLock), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		logf("another supervisor owns %s: %v", dir, err)
		return 1
	}
	fmt.Fprintln(lock, os.Getpid())
	lock.Close()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)

	self := proc.Self()
	// Read before the agent exists: the supervisor can be scheduled again long after the
	// agent began to run, and that time belongs to the run.
	started := time.Now()
	cmd, err := start(dir, s)
	if err != nil {
		logf("%v", err)
		werr := contract.WriteExit(dir, contract.Exit{Code: contract.CodeExecFailed, Err: err.Error(), EndedAt: stamp.Of(started),
			DurationMs: new(int64), EndedMono: endedMono(logf)})
		if werr == nil {
			werr = contract.CreateProc(dir, contract.Proc{Supervisor: self, StartedAt: stamp.Of(started)})
		}
		if werr != nil {
			logf("%v", werr)
			return 1
		}
		return 0
	}
	pgid := cmd.Process.Pid
	tok, _ := proc.OS{}.Token(pgid)
	p := contract.Proc{Supervisor: self, Agent: event.ProcID{PID: pgid, Start: tok}, StartedAt: stamp.Of(started)}
	if s.Timeout > 0 {
		p.Deadline = stamp.Of(started.Add(s.Timeout))
	}
	if err := contract.CreateProc(dir, p); err != nil {
		logf("%v", err)
		syscall.Kill(-pgid, syscall.SIGKILL)
		cmd.Wait()
		return 1
	}
	if ready != nil {
		ready.Close()
	}

	ex := wait(cmd, s, stop)
	// Both reads carry a monotonic reading, so Sub uses it: a wall-clock step
	// between them changes EndedAt but not the duration.
	ended := time.Now()
	ex.EndedAt = stamp.Of(ended)
	ex.DurationMs = new(ended.Sub(started).Milliseconds())
	ex.EndedMono = endedMono(logf)
	if err := contract.WriteExit(dir, ex); err != nil {
		logf("%v", err)
		return 1
	}
	return 0
}

// endedMono is exit.json's ended_mono. A clock that cannot be read is logged and left
// zero: the run's result matters more than its place in a queue.
func endedMono(logf func(string, ...any)) proc.Instant {
	now, err := proc.Now()
	if err != nil {
		logf("ended_mono: %v", err)
		return proc.Instant{}
	}
	return now
}

// start runs the agent as the leader of its own process group, stdin on /dev/null.
func start(dir string, s contract.Spec) (*exec.Cmd, error) {
	if len(s.Argv) == 0 {
		return nil, errors.New("empty argv")
	}
	path, err := lookPath(s.Argv[0], s.Env)
	if err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{
		Path:        path,
		Args:        s.Argv,
		Dir:         s.Dir,
		Env:         append([]string{}, s.Env...),
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
	for _, o := range []struct {
		name string
		to   *io.Writer
	}{{s.Stdout, &cmd.Stdout}, {s.Stderr, &cmd.Stderr}} {
		if o.name == "" {
			continue
		}
		name := o.name
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		*o.to = f
	}
	if err := startCmd(cmd); err != nil {
		return nil, err
	}
	return cmd, nil
}

// startCmd is (*exec.Cmd).Start; a test makes it return late, as under load.
var startCmd = (*exec.Cmd).Start

// lookPath resolves a bare name on the agent's PATH, not the supervisor's.
func lookPath(name string, env []string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	var path string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v
		}
	}
	for _, d := range filepath.SplitList(path) {
		if d == "" {
			d = "."
		}
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("exec %q: %w", name, fs.ErrNotExist)
}

// wait waits for the agent, the deadline or a stop. On the deadline or a stop it
// sends TERM to the group, then KILL after Grace. Once the agent is reaped, it
// sends KILL to the group once more for anything the agent left behind.
func wait(cmd *exec.Cmd, s contract.Spec, stop <-chan os.Signal) contract.Exit {
	pgid := cmd.Process.Pid
	loadStart := load1()
	done := make(chan struct{})
	go func() {
		cmd.Wait()
		close(done)
	}()
	var deadline <-chan time.Time
	if s.Timeout > 0 {
		t := time.NewTimer(s.Timeout)
		defer t.Stop()
		deadline = t.C
	}
	var timedOut, stopped, killed bool
	select {
	case <-done:
	case <-deadline:
		timedOut = true
	case <-stop:
		stopped = true
	}
	if timedOut || stopped {
		syscall.Kill(-pgid, syscall.SIGTERM)
		grace := time.NewTimer(s.Grace)
		select {
		case <-done:
		case <-grace.C:
			syscall.Kill(-pgid, syscall.SIGKILL)
			killed = true
			<-done
		}
		grace.Stop()
	}
	syscall.Kill(-pgid, syscall.SIGKILL)
	ex := contract.ExitOf(cmd.ProcessState.Sys().(syscall.WaitStatus))
	ex.TimedOut, ex.Stopped, ex.Killed = timedOut, stopped, killed
	ex.Resources = resources(cmd.ProcessState, loadStart)
	return ex
}

// resources reads the rusage that reaping the agent returned: the agent and the
// descendants that were waited for. Orphans, detached processes and those the group
// kill takes are not in it.
func resources(ps *os.ProcessState, loadStart *float64) *contract.Resources {
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok {
		return nil
	}
	return &contract.Resources{
		UserMs:       ps.UserTime().Milliseconds(),
		SysMs:        ps.SystemTime().Milliseconds(),
		PeakRSSBytes: int64(ru.Maxrss) * maxRSSUnit,
		ReadBytes:    int64(ru.Inblock) * 512,
		WriteBytes:   int64(ru.Oublock) * 512,
		Load1Start:   loadStart,
		Load1End:     load1(),
	}
}

// Signal stops a run. A live supervisor gets TERM and is waited for, up to the
// spec's Grace plus 5 s, so its exit.json is there on return. A dead supervisor
// left the group alone, so the group gets KILL under proc.KillGroup's guard.
func Signal(dir string, p contract.Proc) error {
	var sys proc.OS
	if proc.Alive(sys, p.Supervisor) {
		if err := syscall.Kill(p.Supervisor.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("supervise: stop %d: %w", p.Supervisor.PID, err)
		}
		limit := 5 * time.Second
		if s, err := contract.ReadSpec(dir); err == nil {
			limit += s.Grace
		}
		for end := time.Now().Add(limit); proc.Alive(sys, p.Supervisor); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				return fmt.Errorf("supervise: supervisor %d still running %s after TERM", p.Supervisor.PID, limit)
			}
		}
	}
	_, err := proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
	return err
}

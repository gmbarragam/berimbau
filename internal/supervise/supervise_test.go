package supervise_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
	"berimbau/internal/supervise"
	"berimbau/internal/testenv"
)

const launchEnv = "BERIMBAU_TEST_LAUNCH"

var self []string

// TestMain makes the test binary its own supervisor, and its own short-lived
// launcher for the detached test.
func TestMain(m *testing.M) {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	self = []string{exe}
	if dir := os.Getenv(launchEnv); dir != "" {
		os.Unsetenv(launchEnv)
		os.Exit(launchOnce(dir))
	}
	if os.Getenv("BERIMBAU_TEST_SUPERVISE") == "1" {
		os.Exit(supervise.Main(os.Args[len(os.Args)-1]))
	}
	os.Setenv("BERIMBAU_TEST_SUPERVISE", "1")
	os.Setenv("BERIMBAU_CONTAIN_OFF", "1") // the containment tests ask for a scope themselves
	code := m.Run()
	testenv.RemoveState()
	os.Exit(code)
}

func launchOnce(dir string) int {
	s, err := contract.ReadSpec(dir)
	if err == nil {
		_, err = supervise.Launch(self, dir, s)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

var sys proc.OS

var host = map[string]string{"PATH": "/usr/bin:/bin", "HOME": "/nonexistent", "LANG": "C", "GH_TOKEN": "secret"}

func agentEnv(work string) []string {
	return contract.Env(contract.EnvInput{
		Project: work, CardID: "c1", Card: filepath.Join(work, "card.md"), Step: "build",
		RunID: "r1", RunDir: work, Attempt: 1, Approvals: filepath.Join(work, "approvals.json"),
		Params: filepath.Join(work, "params.toml"), Allow: []string{"LANG"},
	}, func(k string) (string, bool) { v, ok := host[k]; return v, ok })
}

// newRun returns a run directory and a spec running script with sh in a separate
// working directory.
func newRun(t *testing.T, argv ...string) (string, contract.Spec) {
	t.Helper()
	work := t.TempDir()
	mono, err := proc.Now()
	if err != nil {
		t.Fatal(err)
	}
	return t.TempDir(), contract.Spec{
		LaunchByMono: mono.Add(30 * time.Second),
		Argv:         argv, Dir: work, Env: agentEnv(work),
		Timeout: 30 * time.Second, Grace: 2 * time.Second, LaunchBy: stamp.Of(time.Now().Add(30 * time.Second)),
		Stdout: "stdout.log", Stderr: "stderr.log",
	}
}

func sh(script string) []string { return []string{"/bin/sh", "-c", script} }

func eventually(t *testing.T, what string, cond func() bool) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("timed out waiting for %s", what)
			return false
		}
	}
	return true
}

// nothingLeft fails the test if the supervisor or anything in the agent's group
// outlives it, and kills what it finds.
func nothingLeft(t *testing.T, dir string) {
	t.Cleanup(func() {
		p, err := contract.ReadProc(dir)
		if err != nil {
			return
		}
		if !eventually(t, "the supervisor and the agent group to be gone", func() bool {
			return !proc.Alive(sys, p.Supervisor) && !sys.GroupAlive(p.PGID())
		}) {
			syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
			proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
		}
	})
}

func launch(t *testing.T, dir string, s contract.Spec) contract.Proc {
	t.Helper()
	nothingLeft(t, dir)
	p, err := supervise.Launch(self, dir, s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func waitExit(t *testing.T, dir string) contract.Exit {
	t.Helper()
	var e contract.Exit
	eventually(t, "exit.json", func() bool {
		var err error
		e, err = contract.ReadExit(dir)
		return err == nil
	})
	return e
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExitCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		script string
		code   int
		class  contract.Class
	}{
		{"true", 0, contract.ClassDone},
		{"exit 75", 75, contract.ClassNotYet},
		{"exit 76", 76, contract.ClassNeedsHuman},
		{"echo out; echo err >&2; exit 3", 3, contract.ClassFailed},
	} {
		t.Run(tc.script, func(t *testing.T) {
			t.Parallel()
			dir, s := newRun(t, sh(tc.script)...)
			launch(t, dir, s)
			e := waitExit(t, dir)
			if e.Code != tc.code || e.Class() != tc.class || e.Signal != "" || e.Err != "" || e.TimedOut || e.Killed || e.Stopped {
				t.Fatalf("exit = %+v, want code %d (%s)", e, tc.code, tc.class)
			}
		})
	}
	t.Run("output goes to the spec's files", func(t *testing.T) {
		t.Parallel()
		dir, s := newRun(t, sh("echo out; echo err >&2")...)
		launch(t, dir, s)
		waitExit(t, dir)
		if out, errOut := readFile(t, filepath.Join(dir, "stdout.log")), readFile(t, filepath.Join(dir, "stderr.log")); out != "out\n" || errOut != "err\n" {
			t.Fatalf("stdout %q, stderr %q", out, errOut)
		}
	})
}

func TestExitCarriesTheDuration(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("sleep 0.3")...)
	launch(t, dir, s)
	if e := waitExit(t, dir); e.DurationMs == nil || *e.DurationMs < 300 {
		t.Fatalf("exit = %+v, want duration_ms >= 300 (the agent slept 0.3 s)", e)
	}
}

func TestExitCarriesTheMonotonicEnd(t *testing.T) {
	t.Parallel()
	for name, argv := range map[string][]string{"normal end": sh("exit 75"), "failed exec": {"/nonexistent/agent"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, s := newRun(t, argv...)
			before, err := proc.Now()
			if err != nil {
				t.Fatal(err)
			}
			launch(t, dir, s)
			got := waitExit(t, dir).EndedMono
			after, err := proc.Now()
			if err != nil {
				t.Fatal(err)
			}
			if got.Boot != before.Boot || got.Nanos < before.Nanos || got.Nanos > after.Nanos {
				t.Fatalf("ended_mono = %+v, want between %+v and %+v", got, before, after)
			}
		})
	}
}

func TestExecFailure(t *testing.T) {
	t.Parallel()
	for _, argv0 := range []string{"/nonexistent/agent", "no-such-agent"} {
		t.Run(argv0, func(t *testing.T) {
			t.Parallel()
			dir, s := newRun(t, argv0)
			p := launch(t, dir, s)
			if p.Agent.PID != 0 {
				t.Fatalf("proc = %+v, want no agent", p)
			}
			e, err := contract.ReadExit(dir)
			if err != nil || e.Code != contract.CodeExecFailed || e.Err == "" || e.Class() != contract.ClassFailed ||
				e.DurationMs == nil || *e.DurationMs != 0 {
				t.Fatalf("exit = %+v, %v; want 127 with Err", e, err)
			}
		})
	}
}

func TestTimeoutKillsTheWholeGroup(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("sleep 30 & echo $! > child.pid; wait")...)
	// The timeout drives this test, so it has to leave the shell room to start the
	// child on a loaded machine.
	s.Timeout = 2 * time.Second
	p := launch(t, dir, s)
	e := waitExit(t, dir)
	pid, err := os.ReadFile(filepath.Join(s.Dir, "child.pid"))
	if err != nil {
		t.Fatalf("the timeout ended the shell before it wrote child.pid: %v", err)
	}
	if e.DurationMs == nil || !e.TimedOut || e.Killed || e.Stopped || e.Signal != "term" || e.Class() != contract.ClassTimeout {
		t.Fatalf("exit = %+v, want a timeout ended by TERM", e)
	}
	// The run's length is the monotonic DurationMs: EndedAt and StartedAt are wall
	// clock, which can step back on the host between them.
	if got := time.Duration(*e.DurationMs) * time.Millisecond; got < s.Timeout || p.Deadline != p.StartedAt.Add(s.Timeout) {
		t.Fatalf("ran %s, deadline %s", got, p.Deadline)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(pid)))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the grandchild sleep to be gone", func() bool {
		_, alive := sys.Token(child)
		return !alive && !sys.GroupAlive(p.PGID())
	})
}

func TestNormalExitKillsLeftovers(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("sleep 30 & echo $! > child.pid")...)
	p := launch(t, dir, s)
	if e := waitExit(t, dir); e.Code != 0 || e.Killed {
		t.Fatalf("exit = %+v", e)
	}
	child, err := strconv.Atoi(strings.TrimSpace(readFile(t, filepath.Join(s.Dir, "child.pid"))))
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the background sleep to be gone", func() bool {
		_, alive := sys.Token(child)
		return !alive && !sys.GroupAlive(p.PGID())
	})
}

func TestTermIgnoredEscalatesToKill(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("trap '' TERM; touch trapped; sleep 30")...)
	// The timeout drives this test, so it has to leave the shell room to set its trap
	// on a loaded machine.
	s.Timeout, s.Grace = 2*time.Second, 300*time.Millisecond
	launch(t, dir, s)
	e := waitExit(t, dir)
	if _, err := os.Stat(filepath.Join(s.Dir, "trapped")); err != nil {
		t.Fatalf("the timeout ended the shell before it ignored TERM: %v", err)
	}
	if !e.TimedOut || !e.Killed || e.Signal != "kill" || e.Code != 137 {
		t.Fatalf("exit = %+v, want KILL after the grace", e)
	}
}

func TestSignalStopsALiveRun(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("sleep 30")...)
	p := launch(t, dir, s)
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatal(err)
	}
	e, err := contract.ReadExit(dir)
	if err != nil || !e.Stopped || e.TimedOut || e.Class() != contract.ClassStopped {
		t.Fatalf("exit after Signal = %+v, %v", e, err)
	}
	if proc.Alive(sys, p.Supervisor) {
		t.Fatal("supervisor alive after Signal returned")
	}
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatalf("second Signal: %v", err)
	}
}

func TestSupervisorKilledLeavesTheGroupToTheGuard(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("sleep 30")...)
	p := launch(t, dir, s)
	if err := syscall.Kill(p.Supervisor.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the supervisor to be dead", func() bool { return !proc.Alive(sys, p.Supervisor) })
	if _, err := contract.ReadExit(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("exit.json after kill -9 of the supervisor: %v", err)
	}
	if !sys.GroupAlive(p.PGID()) {
		t.Fatal("agent group died with its supervisor")
	}
	if sent, err := proc.KillGroup(sys, p.Agent, syscall.SIGKILL); !sent || err != nil {
		t.Fatalf("KillGroup = %v, %v", sent, err)
	}
	eventually(t, "the agent group to be gone", func() bool { return !sys.GroupAlive(p.PGID()) })
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatalf("Signal on a dead run: %v", err)
	}
}

func TestAgentGetsExactlyTheContractEnv(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, "env")
	launch(t, dir, s)
	if e := waitExit(t, dir); e.Code != 0 {
		t.Fatalf("env exited %+v", e)
	}
	got := strings.Split(strings.TrimSuffix(readFile(t, filepath.Join(dir, "stdout.log")), "\n"), "\n")
	slices.Sort(got)
	want := slices.Sorted(slices.Values(s.Env))
	if !slices.Equal(got, want) {
		t.Fatalf("agent env =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Contains(got, "LANG=C") || slices.ContainsFunc(got, func(kv string) bool { return strings.HasPrefix(kv, "GH_TOKEN=") }) {
		t.Fatalf("allow list not applied: %v", got)
	}
}

func TestAgentIsolation(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("if read x; then echo data; else echo eof; fi; exec sleep 30")...)
	p := launch(t, dir, s)
	// Launch did not wait for the run: the run has not ended and its agent is alive.
	if e, err := contract.ReadExit(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("exit.json when Launch returned: %+v, %v; want none", e, err)
	}
	if !proc.Alive(sys, p.Agent) {
		t.Fatal("agent not running when Launch returned")
	}
	eventually(t, "the stdin probe", func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "stdout.log"))
		return len(b) > 0
	})
	if out := readFile(t, filepath.Join(dir, "stdout.log")); out != "eof\n" {
		t.Fatalf("stdin probe = %q, want eof", out)
	}
	agentPG, err := unix.Getpgid(p.Agent.PID)
	if err != nil {
		t.Fatal(err)
	}
	supPG, _ := unix.Getpgid(p.Supervisor.PID)
	supSID, _ := unix.Getsid(p.Supervisor.PID)
	ourSID, _ := unix.Getsid(0)
	if agentPG != p.Agent.PID || agentPG == supPG {
		t.Fatalf("agent pgid %d, supervisor pgid %d", agentPG, supPG)
	}
	if supSID != p.Supervisor.PID || supSID == ourSID {
		t.Fatalf("supervisor sid %d, pid %d", supSID, p.Supervisor.PID)
	}
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatal(err)
	}
}

func TestRunOutlivesItsLauncher(t *testing.T) {
	t.Parallel()
	// The agent runs until the test releases it, after the liveness check.
	dir, s := newRun(t, sh("while [ ! -e release ]; do sleep 0.01; done; echo done; exit 3")...)
	if err := contract.WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	nothingLeft(t, dir)
	launcher := exec.Command(self[0])
	launcher.Env = append(os.Environ(), launchEnv+"="+dir)
	if out, err := launcher.CombinedOutput(); err != nil {
		t.Fatalf("launcher: %v\n%s", err, out)
	}
	p, err := contract.ReadProc(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !proc.Alive(sys, p.Supervisor) {
		t.Fatal("supervisor died with its launcher")
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "release"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e := waitExit(t, dir)
	if e.Code != 3 || readFile(t, filepath.Join(dir, "stdout.log")) != "done\n" {
		t.Fatalf("exit = %+v", e)
	}
}

func TestLaunchWaitsForASlowSupervisor(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("exit 0")...)
	nothingLeft(t, dir)
	// The 6 s is the behaviour under test: a supervisor slower than any short clock.
	// sh passes fd 3 on to the real one.
	p, err := supervise.Launch([]string{"/bin/sh", "-c", `sleep 6; exec "$@"`, "sh", self[0]}, dir, s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Supervisor.PID == 0 {
		t.Fatalf("proc = %+v, want a supervisor", p)
	}
	if e := waitExit(t, dir); e.Code != 0 {
		t.Fatalf("exit = %+v", e)
	}
}

func TestLaunchFailsWhenTheSupervisorDies(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("exit 0")...)
	_, err := supervise.Launch([]string{"/bin/sh", "-c", "exit 1", "sh"}, dir, s)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), contract.SupervisorLog) {
		t.Fatalf("Launch = %v, want a missing proc.json and a pointer to %s", err, contract.SupervisorLog)
	}
	if _, err := os.Stat(filepath.Join(dir, contract.ProcFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("proc.json of a dead supervisor: %v", err)
	}
}

// The agent must not hold the ready fd, or Launch would wait for the run.
func TestLaunchReturnsWhileTheAgentRuns(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("while [ ! -e release ]; do sleep 0.01; done")...)
	nothingLeft(t, dir)
	release := func() {
		if err := os.WriteFile(filepath.Join(s.Dir, "release"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	launched := make(chan error, 1)
	go func() {
		_, err := supervise.Launch(self, dir, s)
		launched <- err
	}()
	select {
	case err := <-launched:
		release()
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		release()
		<-launched
		t.Fatal("Launch was still waiting while the agent ran")
	}
	if e := waitExit(t, dir); e.Code != 0 {
		t.Fatalf("exit = %+v", e)
	}
}

// refused is a launch that must start nothing.
func refused(t *testing.T, dir string, s contract.Spec) {
	t.Helper()
	if _, err := supervise.Launch(self, dir, s); err == nil {
		t.Fatal("Launch past its deadline succeeded")
	}
	for _, f := range []string{filepath.Join(dir, contract.ProcFile), filepath.Join(dir, contract.ExitFile), filepath.Join(s.Dir, "started")} {
		if _, err := os.Stat(f); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists after a refused launch", f)
		}
	}
}

// The wall clock steps backwards by seconds under load, so the supervisor judges the
// launch by the monotonic instant and reads the wall clock only without one.
func TestNoStartAfterLaunchByMono(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("touch started")...)
	s.LaunchBy = stamp.Of(time.Now().Add(time.Hour)) // the wall clock reads far before the deadline
	s.LaunchByMono = s.LaunchByMono.Add(-time.Hour)
	refused(t, dir, s)
}

func TestNoStartForAnInstantOfAnotherBoot(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("touch started")...)
	s.LaunchByMono = proc.Instant{Boot: "an-earlier-boot", Nanos: s.LaunchByMono.Nanos}
	refused(t, dir, s)
}

func TestNoStartAfterLaunchByWithoutMono(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("touch started")...)
	s.LaunchByMono = proc.Instant{} // a spec.json written before launch_by_mono
	s.LaunchBy = stamp.Of(time.Now().Add(-time.Hour))
	refused(t, dir, s)
}

func TestStartsWithoutMonoBeforeLaunchBy(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("exit 0")...)
	s.LaunchByMono = proc.Instant{}
	launch(t, dir, s)
	waitExit(t, dir)
}

func TestTwoSupervisorsStartOneAgent(t *testing.T) {
	t.Parallel()
	dir, s := newRun(t, sh("echo x >> runs; sleep 0.3")...)
	if err := contract.WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	nothingLeft(t, dir)
	var sups []*exec.Cmd
	for range 2 {
		c := exec.Command(self[0], dir)
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		sups = append(sups, c)
	}
	var codes []int
	for _, c := range sups {
		c.Wait()
		codes = append(codes, c.ProcessState.ExitCode())
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{0, 1}) {
		t.Fatalf("supervisor exit codes %v, want one 0 and one 1", codes)
	}
	if e := waitExit(t, dir); e.Code != 0 {
		t.Fatalf("exit = %+v", e)
	}
	if runs := readFile(t, filepath.Join(s.Dir, "runs")); runs != "x\n" {
		t.Fatalf("agent ran %d times", strings.Count(runs, "x"))
	}
}

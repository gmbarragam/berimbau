package supervise_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/supervise"
)

var (
	scopeOnce sync.Once
	scopeSkip string
)

// skipUnlessScope skips the test where no transient user scope can be made, and says
// why: the tests behind it are the ones that need a real user systemd and cgroup v2.
func skipUnlessScope(t *testing.T) {
	t.Helper()
	scopeOnce.Do(func() {
		if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
			scopeSkip = "no cgroup v2 at /sys/fs/cgroup"
			return
		}
		out, err := exec.Command("systemd-run", "--user", "--scope", "--quiet", "--collect", "true").CombinedOutput()
		if err != nil {
			scopeSkip = "systemd-run --user --scope true failed: " + strings.TrimSpace(string(out)+" "+err.Error())
		}
	})
	if scopeSkip != "" {
		t.Skip(scopeSkip)
	}
	t.Setenv("BERIMBAU_CONTAIN_OFF", "") // TestMain turns containment off for the other tests
}

// grandchild is a setsid process the agent started: its pid and start token.
type grandchild struct {
	pid int
	tok string
}

// gcScript starts a sleeper in a session of its own, waits for its pid file, then runs
// tail.
func gcScript(tail string) []string {
	return sh(`setsid sh -c 'echo $$ > gc.pid; exec sleep 300' &
while [ ! -s gc.pid ]; do sleep 0.05; done
` + tail)
}

func readGrandchild(t *testing.T, work string) grandchild {
	t.Helper()
	var g grandchild
	eventually(t, "gc.pid", func() bool {
		b, err := os.ReadFile(filepath.Join(work, "gc.pid"))
		if err != nil {
			return false
		}
		g.pid, err = strconv.Atoi(strings.TrimSpace(string(b)))
		return err == nil
	})
	g.tok, _ = sys.Token(g.pid)
	t.Cleanup(func() { // by pid, and only while the token says it is the same process
		if tok, ok := sys.Token(g.pid); ok && tok == g.tok {
			syscall.Kill(g.pid, syscall.SIGKILL)
		}
	})
	return g
}

func (g grandchild) alive() bool {
	tok, ok := sys.Token(g.pid)
	return ok && tok == g.tok
}

func (g grandchild) goneWithin(t *testing.T) {
	t.Helper()
	eventually(t, "the setsid grandchild "+strconv.Itoa(g.pid)+" to be gone", func() bool { return !g.alive() })
}

func TestSetsidGrandchildDiesWhenRunEndsDone(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, gcScript("exit 0")...)
	launch(t, dir, s)
	e := waitExit(t, dir)
	g := readGrandchild(t, s.Dir)
	if e.Code != 0 || e.Reaped < 1 {
		t.Fatalf("exit = %+v, want code 0 and reaped >= 1", e)
	}
	g.goneWithin(t)
}

func TestSetsidGrandchildDiesOnTimeout(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, gcScript("sleep 300")...)
	s.Timeout, s.Grace = time.Second, time.Second
	launch(t, dir, s)
	e := waitExit(t, dir)
	g := readGrandchild(t, s.Dir)
	if !e.TimedOut {
		t.Fatalf("exit = %+v, want timed_out", e)
	}
	g.goneWithin(t)
}

func TestSetsidGrandchildDiesOnStop(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, gcScript("sleep 300")...)
	p := launch(t, dir, s)
	g := readGrandchild(t, s.Dir)
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatal(err)
	}
	if e := waitExit(t, dir); !e.Stopped {
		t.Fatalf("exit = %+v, want stopped", e)
	}
	g.goneWithin(t)
}

// TestSetsidGrandchildSurvivesWithoutContainment is what a run did before the scope:
// the process group kill cannot reach a process that left the group.
func TestSetsidGrandchildSurvivesWithoutContainment(t *testing.T) {
	t.Setenv("BERIMBAU_CONTAIN_OFF", "1")
	dir, s := newRun(t, gcScript("exit 0")...)
	launch(t, dir, s)
	waitExit(t, dir)
	g := readGrandchild(t, s.Dir)
	time.Sleep(300 * time.Millisecond)
	if !g.alive() {
		t.Fatal("the setsid grandchild died without containment: the process group kill reached it")
	}
	if p, err := contract.ReadProc(dir); err != nil || p.ContainOff == "" || p.Cgroup != "" {
		t.Fatalf("proc = %+v, %v: want contain_off set", p, err)
	}
	if !strings.Contains(readFile(t, filepath.Join(dir, contract.SupervisorLog)), "containment: off") {
		t.Errorf("supervisor.log does not say containment is off:\n%s", readFile(t, filepath.Join(dir, contract.SupervisorLog)))
	}
}

func TestSupervisorKilledLeavesNothing(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, gcScript("sleep 300")...)
	p := launch(t, dir, s)
	g := readGrandchild(t, s.Dir)
	if p.Cgroup == "" {
		t.Fatalf("proc = %+v: the run is not in a scope", p)
	}
	syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
	eventually(t, "the supervisor to be dead", func() bool { return !sys.GroupAlive(p.Supervisor.PID) })
	if err := supervise.Signal(dir, p); err != nil {
		t.Fatal(err)
	}
	g.goneWithin(t)
	if b, err := os.ReadFile("/sys/fs/cgroup" + p.Cgroup + "/cgroup.procs"); err == nil && strings.TrimSpace(string(b)) != "" {
		t.Errorf("cgroup.procs after Signal: %q", b)
	}
}

// forkLoop starts n sleeps, writing each pid to pids, and fails when one cannot start.
func forkLoop(n int) []string {
	return sh(`i=0
while [ $i -lt ` + strconv.Itoa(n) + ` ]; do sleep 30 & echo $! >> pids; i=$((i+1)); done
[ "$(wc -l < pids)" -ge ` + strconv.Itoa(n) + ` ] && exit 0
exit 3`)
}

func pidsSeen(t *testing.T, work string) []grandchild {
	t.Helper()
	var out []grandchild
	for _, f := range strings.Fields(readFile(t, filepath.Join(work, "pids"))) {
		pid, _ := strconv.Atoi(f)
		tok, _ := sys.Token(pid)
		out = append(out, grandchild{pid, tok})
	}
	return out
}

func TestTaskLimit(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, forkLoop(40)...)
	s.Contain = contract.Contain{Tasks: 20}
	launch(t, dir, s)
	e := waitExit(t, dir)
	if e.TaskLimit != 20 || !strings.Contains(e.Err, "run_tasks_max = 20") {
		t.Fatalf("exit = %+v, want task_limit 20 and an err naming run_tasks_max = 20", e)
	}
	seen := pidsSeen(t, s.Dir)
	if len(seen) > 20 {
		t.Errorf("%d pids started under a limit of 20", len(seen))
	}
	for _, g := range seen {
		g.goneWithin(t)
	}
}

func TestTaskLimitNotHit(t *testing.T) {
	skipUnlessScope(t)
	dir, s := newRun(t, forkLoop(3)...)
	s.Contain = contract.Contain{Tasks: 20}
	launch(t, dir, s)
	if e := waitExit(t, dir); e.TaskLimit != 0 || e.Err != "" || e.Code != 0 {
		t.Fatalf("exit = %+v, want a clean exit", e)
	}
}

// TestSystemdRunRefusedFallsBack: where systemd-run is there and says no, the run goes
// on as before and says why it is not contained.
func TestSystemdRunRefusedFallsBack(t *testing.T) {
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Skip("no cgroup v2 at /sys/fs/cgroup, so Launch would not try systemd-run")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\necho 'no user bus for you' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/0")
	t.Setenv("BERIMBAU_CONTAIN_OFF", "")
	dir, s := newRun(t, sh("exit 0")...)
	p := launch(t, dir, s)
	if !strings.Contains(p.ContainOff, "no user bus for you") || p.Cgroup != "" {
		t.Fatalf("proc = %+v, want contain_off holding systemd-run's message", p)
	}
	if e := waitExit(t, dir); e.Code != 0 {
		t.Fatalf("exit = %+v", e)
	}
	if log := readFile(t, filepath.Join(dir, contract.SupervisorLog)); !strings.Contains(log, "containment: off") {
		t.Errorf("supervisor.log:\n%s", log)
	}
}

// TestNestedUncontainedSupervisorSparesTheRunAroundIt starts, from inside a contained
// run, a second supervisor without containment, as an agent's own test does. The
// inner supervisor lives in the outer run's scope; at its end it must not empty that
// scope, which would kill the agent that started it.
func TestNestedUncontainedSupervisorSparesTheRunAroundIt(t *testing.T) {
	skipUnlessScope(t)
	inner, innerSpec := newRun(t, sh("exit 0")...)
	if err := contract.WriteSpec(inner, innerSpec); err != nil {
		t.Fatal(err)
	}
	outer := t.TempDir()
	dir, s := newRun(t, sh("while [ ! -e "+strconv.Quote(filepath.Join(outer, contract.ProcFile))+" ]; do sleep 0.05; done\n"+
		// The marker keeps internal/testenv from clearing the variables set here.
		"BERIMBAU_TEST_HERMETIC="+strconv.Quote(self[0])+" BERIMBAU_TEST_SUPERVISE=1 BERIMBAU_CONTAIN_OFF=nested "+
		strconv.Quote(self[0])+" "+strconv.Quote(inner)+
		" && echo survived > survived")...)
	dir = outer
	launch(t, dir, s)
	e := waitExit(t, dir)
	if _, err := os.Stat(filepath.Join(s.Dir, "survived")); e.Code != 0 || err != nil {
		t.Fatalf("outer exit = %+v, survived file: %v; want code 0 and the agent alive after the inner run", e, err)
	}
	if ie, err := contract.ReadExit(inner); err != nil || ie.Code != 0 || ie.Reaped != 0 {
		t.Errorf("inner exit = %+v, %v; want code 0 and nothing reaped", ie, err)
	}
}

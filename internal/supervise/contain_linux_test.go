package supervise

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
)

// fakeCgroup points the cgroup seams at a temporary tree and returns its root.
func fakeCgroup(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	old := cgroupRoot
	cgroupRoot = root
	t.Cleanup(func() { cgroupRoot = old })
	return root
}

func fakeBin(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if script != "" {
		if err := os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
}

func TestWrapOff(t *testing.T) {
	root := fakeCgroup(t)
	os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu pids\n"), 0o644)
	for _, tc := range []struct {
		name, bin, xdg string
		controllers    bool
		want           string
	}{
		{"no systemd-run", "", "/run/user/1", true, "no systemd-run on PATH"},
		{"no runtime dir", "exit 0", "", true, "XDG_RUNTIME_DIR"},
		{"no cgroup v2", "exit 0", "/run/user/1", false, "no cgroup v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeBin(t, tc.bin)
			t.Setenv("XDG_RUNTIME_DIR", tc.xdg)
			if !tc.controllers {
				os.Remove(filepath.Join(root, "cgroup.controllers"))
				t.Cleanup(func() { os.WriteFile(filepath.Join(root, "cgroup.controllers"), nil, 0o644) })
			}
			argv, _, off := wrap([]string{"/x/berimbau", "__run"}, "/runs/r1", contract.Contain{Tasks: 5})
			if !strings.Contains(off, tc.want) {
				t.Errorf("off = %q, want it to name %q", off, tc.want)
			}
			if want := []string{"/x/berimbau", "__run", "/runs/r1"}; !slices.Equal(argv, want) {
				t.Errorf("argv = %v, want %v", argv, want)
			}
		})
	}
}

func TestWrapArgv(t *testing.T) {
	root := fakeCgroup(t)
	os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu pids\n"), 0o644)
	fakeBin(t, "exit 0")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1")
	self := []string{"/x/berimbau", "__run"}
	has := func(argv []string, prefix string) bool {
		return slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, prefix) })
	}
	argv, _, off := wrap(self, "/runs/r1", contract.Contain{})
	if off != "" || has(argv, "TasksMax") || has(argv, "CPUQuota") {
		t.Errorf("no limits: argv %v, off %q: want neither TasksMax nor CPUQuota", argv, off)
	}
	argv, unit, _ := wrap(self, "/runs/r1", contract.Contain{Tasks: 20})
	if !slices.Contains(argv, "TasksMax=20") || has(argv, "CPUQuota") {
		t.Errorf("tasks only: %v", argv)
	}
	argv2, _, _ := wrap(self, "/runs/r1", contract.Contain{Tasks: 20, CPUPercent: 50})
	if !slices.Contains(argv2, "TasksMax=20") || !slices.Contains(argv2, "CPUQuota=50%") {
		t.Errorf("both: %v", argv2)
	}
	if tail := argv2[len(argv2)-3:]; !slices.Equal(tail, []string{"/x/berimbau", "__run", "/runs/r1"}) || argv2[len(argv2)-4] != "--" {
		t.Errorf("command after --: %v", argv2)
	}
	unitArg := func(a []string) string { return a[slices.Index(a, "--unit")+1] }
	if u := unitArg(argv); u != unit || !strings.HasPrefix(u, scopePrefix+"r1-") || !strings.HasSuffix(u, ".scope") || u == unitArg(argv2) {
		t.Errorf("units %q (returned %q) and %q: want the returned unit passed, the run dir's base in each and a different one per call", u, unit, unitArg(argv2))
	}
}

func TestSweepNothingLeft(t *testing.T) {
	fakeCgroup(t)
	killed, err := sweep("/gone.scope", 1)
	if len(killed) != 0 || err != nil {
		t.Fatalf("sweep of a missing cgroup = %v, %v", killed, err)
	}
}

// TestSweepCgroupBeingRemoved: systemd removes a scope once it is empty, and a read
// of cgroup.procs while it goes fails with ENODEV, not ENOENT. Both mean nothing is
// left (CI, 2026-12-18: a tick failed on "cgroup.procs: no such device").
func TestSweepCgroupBeingRemoved(t *testing.T) {
	old := readProcs
	t.Cleanup(func() { readProcs = old })
	readProcs = func(cgroup string) ([]int, error) {
		return nil, &fs.PathError{Op: "read", Path: cgroup + "/cgroup.procs", Err: syscall.ENODEV}
	}
	if killed, err := sweep("/going.scope", 0); len(killed) != 0 || err != nil {
		t.Fatalf("sweep of a cgroup being removed = %v, %v; want nothing and no error", killed, err)
	}
}

func TestSweepSurvivorsReported(t *testing.T) {
	oldRead, oldKill, oldLimit := readProcs, killPid, sweepLimit
	t.Cleanup(func() { readProcs, killPid, sweepLimit = oldRead, oldKill, oldLimit })
	readProcs = func(string) ([]int, error) { return []int{7, 4242, 4243}, nil }
	var sent []int
	killPid = func(p int) error { sent = append(sent, p); return nil }
	sweepLimit = 50 * time.Millisecond
	killed, err := sweep("/x.scope", 7)
	if err == nil || !strings.Contains(err.Error(), "4242") || !strings.Contains(err.Error(), "4243") || strings.Contains(err.Error(), " 7") {
		t.Fatalf("err = %v, want it to name the survivors 4242 and 4243 and not self", err)
	}
	if !slices.Equal(killed, []int{4242, 4243}) || slices.Contains(sent, 7) {
		t.Errorf("killed %v, signalled %v: self must be spared and each pid counted once", killed, sent)
	}
}

// sweepLaunchWindow is the launch deadline of TestMainSweepsItsCgroup. The test is not about
// the deadline (TestNoStartAfterLaunchByMono is), so it is far past any stall of the test
// process: a stalled process once took about 3 minutes, and Main then rightly refused to
// start. Main only compares against the deadline once; it never waits for it.
const sweepLaunchWindow = time.Hour

// TestMainRefusesALaunchPastItsDeadline is the one place where the refusal of Main is tested
// through Main itself: a LaunchByMono already past makes it exit 1 naming the deadline, with no
// agent started and no exit.json. (Every other Main test gives sweepLaunchWindow, so a stall of
// the test process cannot make it refuse.)
func TestMainRefusesALaunchPastItsDeadline(t *testing.T) {
	mono, err := proc.Now()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := contract.WriteSpec(dir, contract.Spec{
		Argv: []string{"/bin/sh", "-c", "touch started"}, Dir: dir, LaunchByMono: mono.Add(-time.Second),
		LaunchBy: stamp.Of(time.Now().Add(sweepLaunchWindow)),
	}); err != nil {
		t.Fatal(err)
	}
	errFile, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	oldErr := os.Stderr
	os.Stderr = errFile
	code := Main(dir)
	os.Stderr = oldErr
	errFile.Close()
	if code != 1 {
		t.Fatalf("Main = %d, want 1", code)
	}
	msg, _ := os.ReadFile(errFile.Name())
	if !strings.Contains(string(msg), "launch_by_mono") || !strings.Contains(string(msg), "has passed") {
		t.Errorf("stderr = %q, want it to say launch_by_mono has passed", msg)
	}
	for _, f := range []string{filepath.Join(dir, contract.ExitFile), filepath.Join(dir, "started")} {
		if _, err := os.Stat(f); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s exists after a refused launch", f)
		}
	}
}

// TestMainSweepsItsCgroup runs the supervisor over a fake cgroup tree: a process the
// agent left behind is killed and counted, and a pids.events max line fails the run
// with the limit named.
func TestMainSweepsItsCgroup(t *testing.T) {
	root := fakeCgroup(t)
	const cg = "/user.slice/berimbau-run-t-1.scope"
	if err := os.MkdirAll(filepath.Join(root, cg), 0o755); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(root, cg, "cgroup.procs")
	os.WriteFile(procs, []byte("4242\n"), 0o644)
	os.WriteFile(filepath.Join(root, cg, "pids.events"), []byte("max 3\n"), 0o644)
	self := filepath.Join(t.TempDir(), "cgroup")
	os.WriteFile(self, []byte("0::"+cg+"\n"), 0o644)
	oldSelf, oldKill := selfCgroupFile, killPid
	selfCgroupFile = self
	killPid = func(int) error { return os.WriteFile(procs, nil, 0o644) }
	t.Cleanup(func() { selfCgroupFile, killPid = oldSelf, oldKill })
	t.Setenv(scopeEnv, filepath.Base(cg))

	mono, err := proc.Now()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := contract.WriteSpec(dir, contract.Spec{
		Argv: []string{"/bin/sh", "-c", "exit 3"}, Dir: dir, LaunchByMono: mono.Add(sweepLaunchWindow),
		LaunchBy: stamp.Of(time.Now().Add(sweepLaunchWindow)), Contain: contract.Contain{Tasks: 3},
	}); err != nil {
		t.Fatal(err)
	}
	if code := Main(dir); code != 0 {
		t.Fatalf("Main = %d", code)
	}
	e, err := contract.ReadExit(dir)
	if err != nil {
		t.Fatal(err)
	}
	if e.Reaped != 1 || e.TaskLimit != 3 || !strings.Contains(e.Err, "run_tasks_max = 3") {
		t.Errorf("exit = %+v, want reaped 1, task_limit 3 and an err naming run_tasks_max = 3", e)
	}
	if p, err := contract.ReadProc(dir); err != nil || p.Cgroup != cg || p.ContainOff != "" {
		t.Errorf("proc = %+v, %v", p, err)
	}
}

// TestOwnCgroupIsOnlyTheScopeMadeForTheRun: a supervisor in a berimbau scope that
// Launch did not name for it (another run's, which started it without a scope) owns
// no cgroup, so it never empties that run's scope.
func TestOwnCgroupIsOnlyTheScopeMadeForTheRun(t *testing.T) {
	self := filepath.Join(t.TempDir(), "cgroup")
	os.WriteFile(self, []byte("0::/user.slice/berimbau-run-outer-1.scope\n"), 0o644)
	old := selfCgroupFile
	selfCgroupFile = self
	t.Cleanup(func() { selfCgroupFile = old })
	for _, tc := range []struct{ unit, path, off string }{
		{"berimbau-run-outer-1.scope", "/user.slice/berimbau-run-outer-1.scope", ""},
		{"", "", "not started in a scope of its own"},
		{"berimbau-run-inner-2.scope", "", "not in its scope berimbau-run-inner-2.scope"},
	} {
		if path, off := ownCgroup(tc.unit); path != tc.path || off != tc.off {
			t.Errorf("ownCgroup(%q) = %q, %q; want %q, %q", tc.unit, path, off, tc.path, tc.off)
		}
	}
}

func TestTaskLimitHit(t *testing.T) {
	root := fakeCgroup(t)
	os.MkdirAll(filepath.Join(root, "a"), 0o755)
	os.WriteFile(filepath.Join(root, "a", "pids.events"), []byte("max 0\n"), 0o644)
	if n := taskLimitHit("/a", 20); n != 0 {
		t.Errorf("max 0: %d", n)
	}
	os.WriteFile(filepath.Join(root, "a", "pids.events"), []byte("max 2\n"), 0o644)
	if n := taskLimitHit("/a", 20); n != 20 {
		t.Errorf("max 2: %d, want the configured 20", n)
	}
}

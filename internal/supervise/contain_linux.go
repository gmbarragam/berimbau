package supervise

import (
	"crypto/rand"
	"encoding/hex"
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
	"time"

	"berimbau/internal/contract"
)

// cgroupRoot is where the cgroup v2 hierarchy is mounted; a test points it elsewhere.
var cgroupRoot = "/sys/fs/cgroup"

// selfCgroupFile lists this process's cgroup; a test points it at a file of its own.
var selfCgroupFile = "/proc/self/cgroup"

// scopePrefix starts the name of every scope wrap creates.
const scopePrefix = "berimbau-run-"

// sweepLimit is how long sweep waits for a cgroup to empty.
var sweepLimit = 5 * time.Second

// readProcs and killPid are the seams sweep reads and signals through.
var (
	readProcs = func(cgroup string) ([]int, error) {
		b, err := os.ReadFile(filepath.Join(cgroupRoot, cgroup, "cgroup.procs"))
		if err != nil {
			return nil, err
		}
		var out []int
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil {
				out = append(out, n)
			}
		}
		return out, nil
	}
	killPid = func(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }
)

// wrap is the command that starts the supervisor inside its own transient systemd
// scope, so everything the run starts stays in one cgroup, and the scope's unit name.
// When that is not possible it returns the plain command and off says why.
func wrap(self []string, dir string, c contract.Contain) (argv []string, unit, off string) {
	plain := append(slices.Clone(self), dir)
	sd, err := exec.LookPath("systemd-run")
	switch {
	case err != nil:
		return plain, "", "no systemd-run on PATH"
	case os.Getenv("XDG_RUNTIME_DIR") == "":
		return plain, "", "XDG_RUNTIME_DIR is not set"
	}
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return plain, "", "no cgroup v2 at " + cgroupRoot
	}
	var rnd [4]byte
	rand.Read(rnd[:])
	base := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, filepath.Base(dir))
	unit = scopePrefix + base + "-" + hex.EncodeToString(rnd[:]) + ".scope"
	argv = []string{sd, "--user", "--scope", "--quiet", "--collect", "--unit", unit}
	if c.Tasks > 0 {
		argv = append(argv, "-p", "TasksMax="+strconv.Itoa(c.Tasks))
	}
	if c.CPUPercent > 0 {
		argv = append(argv, "-p", "CPUQuota="+strconv.Itoa(c.CPUPercent)+"%")
	}
	return append(append(argv, "--"), plain...), unit, ""
}

// ownCgroup is the cgroup path of this process when it lives in unit, the scope wrap
// made for this run; otherwise off says why not. A supervisor that another run's
// process started without a scope lives in that run's scope, which is not its own.
func ownCgroup(unit string) (path, off string) {
	if unit == "" {
		return "", "not started in a scope of its own"
	}
	b, err := os.ReadFile(selfCgroupFile)
	if err != nil {
		return "", err.Error()
	}
	for _, l := range strings.Split(string(b), "\n") {
		p, ok := strings.CutPrefix(l, "0::")
		if !ok {
			continue
		}
		if filepath.Base(p) == unit {
			return p, ""
		}
		return "", "not in its scope " + unit
	}
	return "", "no cgroup v2"
}

// sweep kills every process in cgroup except self (0: none is spared) and waits until
// only self remains. It returns the pids it killed. A cgroup that is gone is empty.
func sweep(cgroup string, self int) ([]int, error) {
	var killed []int
	end := time.Now().Add(sweepLimit)
	for {
		pids, err := readProcs(cgroup)
		// A scope systemd is removing reads as ENODEV, one already gone as ENOENT.
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENODEV) {
			return killed, nil
		}
		if err != nil {
			return killed, err
		}
		pids = slices.DeleteFunc(pids, func(p int) bool { return p == self })
		if len(pids) == 0 {
			return killed, nil
		}
		for _, p := range pids {
			if err := killPid(p); err == nil && !slices.Contains(killed, p) {
				killed = append(killed, p)
			}
		}
		if time.Now().After(end) {
			return killed, fmt.Errorf("supervise: %d process(es) still in %s after %s: %v", len(pids), cgroup, sweepLimit, pids)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// taskLimitHit is limit when the cgroup's pids.events counted a fork refused at its
// task limit, else 0.
func taskLimitHit(cgroup string, limit int) int {
	b, err := os.ReadFile(filepath.Join(cgroupRoot, cgroup, "pids.events"))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "max "); ok {
			if n, _ := strconv.Atoi(strings.TrimSpace(v)); n > 0 {
				return limit
			}
		}
	}
	return 0
}

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/machine"
	"berimbau/internal/upgrade"
)

// spawnUpdateCheck is replaced by tests: the test binary must not run itself again.
var spawnUpdateCheck = startUpdateCheck

// notifyUpdate runs after a command named name succeeded: in a terminal, it says once
// a day that a newer release is out, and starts the check that learns of one. It
// never waits for that check, changes no exit code and says nothing of its errors.
func notifyUpdate(stdout, stderr io.Writer, name string, a call) {
	switch name {
	case "status", "inbox", "card":
	default:
		return
	}
	if a.json || !askable(stdout) || !askable(stderr) || updateCheckOff() {
		return
	}
	path, err := config.DefaultPath()
	if err != nil {
		return
	}
	if on, err := config.UpdateCheck(path); err != nil || !on {
		return
	}
	dir, err := updateDir()
	if err != nil {
		return
	}
	line, refresh, _ := upgrade.Notice(dir, engine.Version, upgradeCommand())
	if line != "" {
		fmt.Fprintln(stderr, line)
	}
	if refresh {
		_ = spawnUpdateCheck()
	}
}

// updateCheckOff reports whether the environment turns the check for a newer release
// off: inside a run, in CI or by the person's variable.
func updateCheckOff() bool {
	_, inRun := os.LookupEnv("BERIMBAU_RUN_DIR")
	return inRun || os.Getenv("CI") != "" || os.Getenv("BERIMBAU_NO_UPDATE_CHECK") != ""
}

// updateDir is where the check for a newer release keeps what it knows.
func updateDir() (string, error) {
	state, err := machine.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(state, "update"), nil
}

// upgradeCommand is what upgrades the running binary.
func upgradeCommand() string {
	exe, err := executablePath()
	if err != nil {
		exe = ""
	}
	return upgrade.Command(exe)
}

// startUpdateCheck starts `__update-check` in a session of its own, with no stdio of
// this process, so no pipe or terminal is held open, and does not wait for it.
func startUpdateCheck() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "__update-check") // nil stdio is the null device
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// updateCheck is `__update-check`: it asks for the latest release and keeps the
// answer. It prints nothing.
func updateCheck(ctx context.Context) {
	if updateCheckOff() {
		return
	}
	if dir, err := updateDir(); err == nil {
		_ = upgrade.Refresh(ctx, dir, os.Getenv("BERIMBAU_RELEASE_URL"))
	}
}

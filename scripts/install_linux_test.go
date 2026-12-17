package scripts

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// loggingBinary is a berimbau that logs its arguments to $STUB_LOG, says whether init
// had a terminal, and fails `service` when $STUB_FAIL is set.
const loggingBinary = `#!/bin/sh
echo "$*" >>"$STUB_LOG"
[ "$1" = version ] && echo 'berimbau 9.9.9 (commit test)'
if [ "$1" = init ] && [ -t 0 ] && [ -t 1 ]; then echo 'init had a terminal' >>"$STUB_LOG"; fi
[ "$1" = service ] && [ -n "${STUB_FAIL:-}" ] && exit 1
exit 0
`

type offer struct {
	screen, stdout string
	log            []string
	home, dir      string
}

// installOnTerminal runs install.sh from stdin, as `curl | sh` does, in dir, with a
// pseudo-terminal as its controlling terminal and typed typed ahead on it.
func installOnTerminal(t *testing.T, dir, typed string, env ...string) offer {
	t.Helper()
	needSum(t)
	needCurl(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()

	rel := releaseOf(t, runtime.GOOS, runtime.GOARCH, "", loggingBinary)
	o := offer{home: t.TempDir(), dir: dir}
	log := filepath.Join(t.TempDir(), "log")
	stub := t.TempDir()
	if err := os.WriteFile(filepath.Join(stub, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := os.Open("../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	defer script.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh")
	cmd.Dir, cmd.Stdin = dir, script
	cmd.Env = append([]string{
		"HOME=" + o.home, "BERIMBAU_BIN_DIR=" + t.TempDir(), "BERIMBAU_RELEASE_URL=" + rel.url, "STUB_LOG=" + log,
		"PATH=" + stub + ":" + tools(t, append(installTools, "git", "sha256sum", "shasum")...),
	}, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.ExtraFiles = []*os.File{slave} // fd 3 of the child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}

	var shown bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(&shown, master)
	}()
	if _, err := master.WriteString(typed); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Run(); err != nil {
		t.Errorf("install.sh: %v\n%s", err, out.String())
	}
	slave.Close()
	<-done
	o.screen, o.stdout = shown.String(), out.String()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	o.log = strings.Split(strings.TrimSpace(string(data)), "\n")
	t.Logf("terminal:\n%s\noutput:\n%s\nlog: %q", o.screen, o.stdout, o.log)
	return o
}

// A command of scripts/verify has no controlling terminal, so install.sh run by a
// scenario asks nothing of the person who runs verify.
func TestVerifyCommandsHaveNoTerminal(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	const code = `
import os, runpy
v = runpy.run_path("verify")
v["run"]("t", ["sh", "-c", "if (: </dev/tty) 2>/dev/null; then echo has-terminal; else echo no-terminal; fi"], ".", dict(os.environ))
`
	cmd := exec.Command("python3", "-c", code)
	cmd.ExtraFiles = []*os.File{slave} // fd 3 of the child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "\nno-terminal\n") {
		t.Errorf("%v\n%s", err, out)
	}
}

func gitDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	return dir
}

func (o offer) wantLog(t *testing.T, want ...string) {
	t.Helper()
	if got := strings.Join(o.log, "|"); got != strings.Join(want, "|") {
		t.Errorf("berimbau was run with %q, want %q", o.log, want)
	}
}

func TestInstallOffersYes(t *testing.T) {
	o := installOnTerminal(t, gitDir(t), "y\n\n")
	o.wantLog(t, "version", "service install", "init", "init had a terminal")
}

func TestInstallOffersNo(t *testing.T) {
	o := installOnTerminal(t, gitDir(t), "n\nn\n")
	o.wantLog(t, "version")
}

func TestInstallOffersScan(t *testing.T) {
	o := installOnTerminal(t, t.TempDir(), "n\n~/code\n")
	o.wantLog(t, "version", "boards scan -i "+o.home+"/code")
	installOnTerminal(t, t.TempDir(), "n\n\n").wantLog(t, "version")
}

// init runs at the top of the project: a relative bin dir must still name the binary there.
func TestInstallOffersWithRelativeBinDir(t *testing.T) {
	sub := filepath.Join(gitDir(t), "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	o := installOnTerminal(t, sub, "n\ny\n", "BERIMBAU_BIN_DIR=bin")
	o.wantLog(t, "version", "init", "init had a terminal")
}

func TestInstallExistingBoard(t *testing.T) {
	dir := gitDir(t)
	if err := os.Mkdir(filepath.Join(dir, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	o := installOnTerminal(t, dir, "n\n")
	o.wantLog(t, "version")
	if !strings.Contains(o.stdout, "boards add") || strings.Contains(o.screen, "Set up") {
		t.Errorf("want the boards add command and no setup question:\n%s%s", o.screen, o.stdout)
	}
}

func TestInstallAsksNothingWithoutTerminal(t *testing.T) {
	needSum(t)
	needCurl(t)
	log := filepath.Join(t.TempDir(), "log")
	r := runInstall(t, releaseOf(t, runtime.GOOS, runtime.GOARCH, "", loggingBinary), "STUB_LOG="+log)
	data, err := os.ReadFile(log)
	if r.code != 0 || err != nil || string(data) != "version\n" || !strings.Contains(r.stdout, "Next: ") {
		t.Errorf("exit %d, log %q %v\n%s", r.code, data, err, r.all())
	}
}

func TestInstallAsksNothingWhenVariableSet(t *testing.T) {
	for _, v := range []string{"BERIMBAU_SERVICE=1", "BERIMBAU_SERVICE=", "BERIMBAU_SETUP=1", "BERIMBAU_SETUP="} {
		t.Run(v, func(t *testing.T) {
			// Yes is typed ahead: a script that asks runs what it must not.
			o := installOnTerminal(t, gitDir(t), "y\ny\n", v)
			o.wantLog(t, "version")
			if strings.Contains(o.screen, "[Y/n]") || !strings.Contains(o.stdout, "Next: ") {
				t.Errorf("asked, or no next step:\n%s%s", o.screen, o.stdout)
			}
		})
	}
}

func TestInstallOfferEndOfInput(t *testing.T) {
	o := installOnTerminal(t, gitDir(t), "\x04")
	o.wantLog(t, "version")
}

func TestInstallSurvivesFailedOffer(t *testing.T) {
	o := installOnTerminal(t, gitDir(t), "y\nn\n", "STUB_FAIL=1")
	o.wantLog(t, "version", "service install")
	if !strings.Contains(o.stdout, "service install") {
		t.Errorf("the command to run is not printed:\n%s", o.stdout)
	}
}

func TestPostinstallOnlyPrints(t *testing.T) {
	stub, log := t.TempDir(), filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(filepath.Join(stub, "berimbau"), []byte(loggingBinary), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "../packaging/postinstall.sh")
	cmd.Env = []string{"PATH=" + stub + ":" + os.Getenv("PATH"), "STUB_LOG=" + log}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"berimbau service install", "berimbau init", "berimbau boards scan -i <dir>"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Errorf("the postinstall ran berimbau: %v", err)
	}
}

// Package systemd is the one place that writes a systemd user unit file or runs
// systemctl or loginctl. The unit puts `berimbau serve` under `systemctl --user`.
package systemd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"berimbau/internal/atomicfile"
)

// UnitName is the one unit berimbau installs.
const UnitName = "berimbau.service"

// Unit is what a unit file says.
type Unit struct {
	Name        string
	Description string
	Exec        string   // the executable, an absolute path
	Args        []string // its arguments
	Path        string   // the PATH the service runs with
}

// Render is the unit file's text.
func (u Unit) Render() (string, error) {
	if strings.ContainsAny(u.Path, "\r\n") {
		return "", errors.New("systemd: PATH holds a newline")
	}
	if strings.ContainsAny(u.Description, "\r\n") {
		return "", errors.New("systemd: description holds a newline")
	}
	words := []string{u.Exec}
	words = append(words, u.Args...)
	for i, w := range words {
		if strings.ContainsAny(w, "\r\n") {
			return "", errors.New("systemd: the command line holds a newline")
		}
		words[i] = quoteWord(w)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Unit]\nDescription=%s\n\n", u.Description)
	fmt.Fprintf(&b, "[Service]\nExecStart=%s\n", strings.Join(words, " "))
	fmt.Fprintf(&b, "Environment=\"PATH=%s\"\n", escapeEnv(u.Path))
	// KillMode=process: a stop, restart or crash signals only serve (the main pid) and
	// leaves the __run supervisors and agents in the cgroup running; the next serve
	// adopts them. The default control-group kills them all, setsid notwithstanding;
	// mixed would SIGKILL the rest after the stop timeout; none would not stop serve.
	b.WriteString("KillMode=process\n")
	b.WriteString("Restart=on-failure\nRestartSec=10\n\n[Install]\nWantedBy=default.target\n")
	return b.String(), nil
}

// escapeEnv escapes what systemd reads in a quoted Environment= assignment.
func escapeEnv(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%").Replace(s)
}

// quoteWord is w as one word of an ExecStart= line: quoted when it holds anything
// systemd would split or expand, and with % and $ doubled (specifiers and variables).
func quoteWord(w string) string {
	s := strings.NewReplacer("%", "%%", "$", "$$").Replace(w)
	if w != "" && !strings.ContainsAny(w, " \t'\"\\;") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// Dir is the user unit directory: $XDG_CONFIG_HOME/systemd/user, else
// $HOME/.config/systemd/user.
func Dir() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "systemd", "user"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("systemd: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

// UnitPath is where the unit called name lives.
func UnitPath(name string) (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, name), nil
}

// Installed reports whether the unit file exists.
func Installed(name string) (bool, error) {
	p, err := UnitPath(name)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Systemctl runs `systemctl --user`.
type Systemctl struct{}

// Run runs systemctl --user with args. A non-zero exit is code, not err; err is a
// systemctl that is not there or did not start.
func (Systemctl) Run(ctx context.Context, args ...string) (stdout string, code int, err error) {
	stdout, _, code, err = run(ctx, args...)
	return stdout, code, err
}

// run is Systemctl.Run that also returns stderr, where systemctl says why it failed.
func run(ctx context.Context, args ...string) (stdout, stderr string, code int, err error) {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		return "", "", -1, errors.New("systemd: systemctl is not on PATH (berimbau service needs systemd)")
	}
	cmd := exec.CommandContext(ctx, path, append([]string{"--user"}, args...)...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return out.String(), errOut.String(), 0, nil
	case errors.As(err, &ee):
		return out.String(), errOut.String(), ee.ExitCode(), nil
	}
	return out.String(), errOut.String(), -1, fmt.Errorf("systemd: systemctl: %w", err)
}

// must runs systemctl and turns a non-zero exit into an error.
func must(ctx context.Context, args ...string) error {
	out, errOut, code, err := run(ctx, args...)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("systemd: systemctl --user %s failed (exit %d): %s", strings.Join(args, " "), code, strings.TrimSpace(out+errOut))
	}
	return nil
}

// Install writes the unit, reloads systemd and enables and starts it. It restarts
// the service when the file changed under a service that was already running.
func Install(ctx context.Context, u Unit) (changed bool, err error) {
	text, err := u.Render()
	if err != nil {
		return false, err
	}
	path, err := UnitPath(u.Name)
	if err != nil {
		return false, err
	}
	old, readErr := os.ReadFile(path)
	existed := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return false, fmt.Errorf("systemd: %w", readErr)
	}
	changed = !existed || string(old) != text
	if changed {
		if err := writeAtomic(path, text); err != nil {
			return false, err
		}
	}
	if err := must(ctx, "daemon-reload"); err != nil {
		return changed, err
	}
	wasActive := false
	if changed && existed {
		state, err := Active(ctx, u.Name)
		if err != nil {
			return changed, err
		}
		wasActive = state == "active"
	}
	if err := must(ctx, "enable", "--now", u.Name); err != nil {
		return changed, err
	}
	if wasActive {
		if err := Restart(ctx, u.Name); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// Restart restarts the unit called name.
func Restart(ctx context.Context, name string) error {
	return must(ctx, "restart", name)
}

// RestartCommand is what a person types to do what Restart does.
func RestartCommand(name string) string {
	return "systemctl --user restart " + name
}

// writeAtomic writes text to path through a temp file in the same directory.
func writeAtomic(path, text string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("systemd: %w", err)
	}
	if err := atomicfile.Write(path, []byte(text), 0o644); err != nil {
		return fmt.Errorf("systemd: %w", err)
	}
	return nil
}

// Uninstall stops and disables the unit (one that is not there is fine), removes its
// file and reloads systemd.
func Uninstall(ctx context.Context, name string) error {
	path, err := UnitPath(name)
	if err != nil {
		return err
	}
	// A unit that is not loaded makes disable fail; that is the state we want.
	if _, _, err := (Systemctl{}).Run(ctx, "disable", "--now", name); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("systemd: %w", err)
	}
	return must(ctx, "daemon-reload")
}

// Active is what `systemctl is-active` prints: active, inactive, failed, activating...
// It reads the output, not the exit code.
func Active(ctx context.Context, name string) (string, error) {
	out, code, err := Systemctl{}.Run(ctx, "is-active", name)
	if err != nil {
		return "", err
	}
	state := strings.TrimSpace(out)
	if state == "" {
		return "", fmt.Errorf("systemd: systemctl --user is-active %s printed nothing (exit %d)", name, code)
	}
	return state, nil
}

// Linger reports whether user's services outlive their sessions (loginctl enable-linger).
// Without it a user unit does not survive a reboot or a WSL restart. An error is a
// loginctl that cannot say, never a "no".
func Linger(ctx context.Context, user string) (bool, error) {
	path, err := exec.LookPath("loginctl")
	if err != nil {
		return false, errors.New("systemd: loginctl is not on PATH")
	}
	var errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, path, "show-user", user, "--property=Linger", "--value")
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("systemd: loginctl show-user: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	switch v := strings.TrimSpace(string(out)); v {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	default:
		return false, fmt.Errorf("systemd: loginctl show-user said %q, not yes or no", v)
	}
}

// MainPID is the pid systemd has for the unit's main process; 0 when it has none.
func MainPID(ctx context.Context, name string) (int, error) {
	out, code, err := Systemctl{}.Run(ctx, "show", "-p", "MainPID", "--value", name)
	if err != nil {
		return 0, err
	}
	if code != 0 {
		return 0, fmt.Errorf("systemd: systemctl --user show %s failed (exit %d)", name, code)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("systemd: MainPID of %s: %w", name, err)
	}
	return pid, nil
}

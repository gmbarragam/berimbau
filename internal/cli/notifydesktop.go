package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/BurntSushi/toml"

	"berimbau/internal/config"
	"berimbau/internal/notify"
)

// desktop finds the program that shows notifications here (notify.Desktop). A variable
// so that no test of this package shows a real one.
var desktop = notify.Desktop

// notifyDesktop is `berimbau notify-desktop`, the program of the notifier init offers.
// It opens no board, writes no event and runs no notifier pass.
func notifyDesktop(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("notify-desktop", ownSpecs["notify-desktop"], args)
	if err == nil && a.json {
		err = errors.New("notify-desktop has no --json")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau notify-desktop: %v\nusage: berimbau notify-desktop < payload.json\n", err)
		return exitInvalid
	}
	payload, err := io.ReadAll(stdin)
	var title, body string
	var ok bool
	if err == nil {
		title, body, ok, err = notify.Message(payload)
	}
	if err == nil && ok {
		err = notify.Show(ctx, goos, title, body)
	}
	return exitCode(stderr, "notify-desktop", err)
}

// notifierBlock is the [[notifier]] init writes. argv[0] is the name "berimbau" when
// PATH finds this binary by it, and its absolute path when not: config.Load resolves it
// on every command.
func notifierBlock() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if found, err := exec.LookPath("berimbau"); err == nil {
		a, errA := os.Stat(found)
		b, errB := os.Stat(exe)
		if errA == nil && errB == nil && os.SameFile(a, b) {
			exe = "berimbau"
		}
	}
	return `[[notifier]]
name = "desktop"
argv = [` + tomlString(exe) + `, "notify-desktop"]
kinds = ["parked", "run_ended", "assigned", "flow_behind"]
env = ["DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR"]
`, nil
}

// canOffer reports whether init may offer the notifier with the config at path: this
// system shows notifications, and the config loads and says nothing about notifiers.
func canOffer(path, project string) bool {
	if _, ok := desktop(goos); !ok {
		return false
	}
	var have map[string]any
	md, err := toml.DecodeFile(path, &have)
	if err != nil || md.IsDefined("notifier") {
		return false
	}
	_, err = config.Load(path, project)
	return err == nil
}

// appendNotifier adds block at the end of the config at path, where it is safe TOML
// after any top-level key or table.
func appendNotifier(path, block string) error {
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	add := "\n" + block
	if len(old) > 0 && !strings.HasSuffix(string(old), "\n") {
		add = "\n" + add
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(add)
	return errors.Join(err, f.Close())
}

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/systemd"
)

const serviceUsage = "usage: berimbau service install|uninstall|status [--json]"

// goos is the platform; a test replaces it.
var goos = runtime.GOOS

// serviceActions are the subcommands of service.
var serviceActions = map[string]func(ctx context.Context, stdout io.Writer, asJSON bool) error{
	"install": func(ctx context.Context, w io.Writer, _ bool) error { return serviceInstall(ctx, w) },
	"uninstall": func(ctx context.Context, w io.Writer, _ bool) error {
		return serviceUninstall(ctx, w)
	},
	"status": serviceStatus,
}

// serviceCmd is `service install|uninstall|status`: serve under `systemctl --user`.
func serviceCmd(ctx context.Context, args []string, stdout, stderr io.Writer, _ NewRepo) int {
	a, err := parse("service", ownSpecs["service"], args)
	var action func(context.Context, io.Writer, bool) error
	if err == nil {
		action = serviceActions[a.pos[0]]
		switch {
		case action == nil:
			err = fmt.Errorf("unknown subcommand %q", a.pos[0])
		case a.json && a.pos[0] != "status":
			err = errors.New("--json goes with status only")
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau service: %v\n%s\n", err, serviceUsage)
		return exitInvalid
	}
	if os.Getenv("BERIMBAU_CONTRACT") != "" {
		return exitCode(stderr, "service", errors.New("people commands cannot run inside an agent or a check"))
	}
	if goos == "darwin" {
		fmt.Fprintln(stderr, "berimbau service: not supported yet on macOS (launchd); with Homebrew, run: brew services start berimbau")
		return exitInvalid
	}
	return exitCode(stderr, "service", action(ctx, stdout, a.json))
}

func serviceInstall(ctx context.Context, stdout io.Writer) error {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return err
	}
	path := os.Getenv("PATH")
	if path == "" {
		return errors.New("PATH is empty here: the service would not find go, gh, git or claude; run it from your shell")
	}
	if _, err := systemd.Install(ctx, systemd.Unit{
		Name:        systemd.UnitName,
		Description: "berimbau serve: ticks every registered board",
		Exec:        exe,
		Args:        []string{"serve"},
		Path:        path,
	}); err != nil {
		return err
	}
	unitPath, err := systemd.UnitPath(systemd.UnitName)
	if err != nil {
		return err
	}
	state, err := systemd.Active(ctx, systemd.UnitName)
	if err != nil {
		return err
	}
	if state != "active" {
		state = "inactive"
	}
	fmt.Fprintf(stdout, "installed %s\nPATH=%s\n%s\n", unitPath, path, state)
	return nil
}

func serviceUninstall(ctx context.Context, stdout io.Writer) error {
	installed, err := systemd.Installed(systemd.UnitName)
	if err != nil {
		return err
	}
	if !installed {
		fmt.Fprintln(stdout, "not installed")
		return nil
	}
	if err := systemd.Uninstall(ctx, systemd.UnitName); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "removed")
	return nil
}

// boardTick is one registered board's line in service status.
type boardTick struct {
	Path     string `json:"path"`
	LastTick string `json:"last_tick"` // RFC3339 mtime of serve-tick; "" when there is none
	Result   string `json:"result"`    // ok, error: <msg>, never ticked or missing
	age      time.Duration
}

func (b boardTick) String() string {
	if b.LastTick == "" {
		return fmt.Sprintf("%s: %s", b.Path, b.Result)
	}
	return fmt.Sprintf("%s: last tick %s (%s ago) %s", b.Path, b.LastTick, b.age, b.Result)
}

// readBoardTick reads what serve left at b.
func readBoardTick(b boards.Board) boardTick {
	t := boardTick{Path: b.Path}
	if !hasBoard(b.Path) {
		t.Result = "missing"
		return t
	}
	file := filepath.Join(b.Path, ".berimbau", "runs", serveTickFile)
	fi, err := os.Stat(file)
	if err != nil {
		t.Result = "never ticked"
		return t
	}
	data, _ := os.ReadFile(file)
	t.Result, _, _ = strings.Cut(strings.TrimSpace(string(data)), "\n")
	if t.Result == "" {
		t.Result = "ok"
	}
	t.LastTick = fi.ModTime().Format(time.RFC3339)
	t.age = time.Since(fi.ModTime()).Round(time.Second)
	return t
}

func serviceStatus(ctx context.Context, stdout io.Writer, asJSON bool) error {
	state, version, commit := "not installed", "unknown (not running)", "unknown"
	installed, err := systemd.Installed(systemd.UnitName)
	if err != nil {
		return err
	}
	file, err := boards.DefaultPath()
	if err != nil {
		return err
	}
	if installed {
		var serr error
		if state, serr = systemd.Active(ctx, systemd.UnitName); serr != nil {
			state = "unknown (" + serr.Error() + ")"
		} else if pid, perr := systemd.MainPID(ctx, systemd.UnitName); perr == nil && pid > 0 {
			if info, ok := readServeJSON(filepath.Join(filepath.Dir(file), serveJSONFile)); ok && info.PID == pid {
				version, commit = info.Version, info.Commit
			}
		}
	}
	reg, err := boards.LoadReal(file)
	if err != nil {
		return err
	}
	ticks := []boardTick{}
	for _, b := range reg.Boards {
		ticks = append(ticks, readBoardTick(b))
	}
	_, merr := machineWIP("")
	machineErr := ""
	if merr != nil {
		machineErr = merr.Error()
	}
	if asJSON {
		if commit == "unknown" {
			version = "unknown"
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Service      string      `json:"service"`
			Version      string      `json:"version"`
			Commit       string      `json:"commit"`
			Boards       []boardTick `json:"boards"`
			MachineError string      `json:"machine_error,omitempty"`
		}{state, version, commit, ticks, machineErr})
	}
	fmt.Fprintf(stdout, "service: %s\n", state)
	if commit == "unknown" {
		fmt.Fprintf(stdout, "version: %s\n", version)
	} else {
		fmt.Fprintf(stdout, "version: %s (commit %s)\n", version, commit)
	}
	for _, t := range ticks {
		fmt.Fprintln(stdout, t)
	}
	if machineErr != "" {
		fmt.Fprintf(stdout, "machine: error: %s\n", machineErr)
	}
	return nil
}

func readServeJSON(path string) (serveInfo, bool) {
	data, err := os.ReadFile(path)
	var info serveInfo
	if err != nil || json.Unmarshal(data, &info) != nil {
		return serveInfo{}, false
	}
	return info, true
}

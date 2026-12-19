package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// fakeSystemctl puts a systemctl first on PATH that logs its arguments one call a line,
// answers is-active with $FAKE_ACTIVE and show with $FAKE_PID, and sends the unit
// directory to a temp XDG_CONFIG_HOME. It returns the log's path and the unit's.
func fakeSystemctl(t *testing.T) (log, unit string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	write(t, filepath.Join(dir, "systemctl"), "#!/bin/sh\necho \"$*\" >> "+log+"\n"+
		"case \"$2\" in\nis-active) echo \"${FAKE_ACTIVE:-active}\";;\nshow) echo \"${FAKE_PID:-0}\";;\nesac\n", 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	return log, filepath.Join(xdg, "systemd", "user", "berimbau.service")
}

func service(args ...string) (stdout, stderr string, code int) {
	var out, errb bytes.Buffer
	code = cli.Main(append([]string{"service"}, args...), strings.NewReader(""), &out, &errb, gitrepo.New)
	return out.String(), errb.String(), code
}

func calls(t *testing.T, log string) string {
	t.Helper()
	data, _ := os.ReadFile(log)
	return string(data)
}

func TestServiceInstallPrintsPATH(t *testing.T) {
	newRepo(t)
	log, unit := fakeSystemctl(t)
	t.Setenv("PATH", "/tmp/x:/usr/bin")
	t.Setenv("PATH", filepath.Dir(log)+":"+os.Getenv("PATH"))
	out, errOut, code := service("install")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	path := os.Getenv("PATH")
	for _, want := range []string{"installed " + unit + "\n", "PATH=" + path + "\n", "\nactive\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	data, err := os.ReadFile(unit)
	if err != nil || !strings.Contains(string(data), `Environment="PATH=`+path+`"`) ||
		!strings.Contains(string(data), "serve") {
		t.Fatalf("unit: %v\n%s", err, data)
	}
	got := calls(t, log)
	if !strings.Contains(got, "--user daemon-reload") || !strings.Contains(got, "--user enable --now berimbau.service") {
		t.Fatalf("calls:\n%s", got)
	}
}

func TestServiceInstallEmptyPATH(t *testing.T) {
	newRepo(t)
	log, unit := fakeSystemctl(t)
	t.Setenv("PATH", "")
	_, errOut, code := service("install")
	if code != 1 || !strings.Contains(errOut, "PATH") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	if _, err := os.Stat(unit); err == nil {
		t.Fatal("a unit was written")
	}
	if calls(t, log) != "" {
		t.Fatalf("systemctl was called:\n%s", calls(t, log))
	}
}

func TestServiceStatusInactive(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	service("install")
	t.Setenv("FAKE_ACTIVE", "inactive")
	if out, _, code := service("status"); code != 0 || !strings.HasPrefix(out, "service: inactive\n") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	t.Setenv("FAKE_ACTIVE", "active")
	if out, _, code := service("status"); code != 0 || !strings.HasPrefix(out, "service: active\n") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	t.Setenv("FAKE_ACTIVE", "failed")
	if out, _, _ := service("status"); !strings.HasPrefix(out, "service: failed\n") {
		t.Fatalf("failed:\n%s", out)
	}
}

func TestServiceStatusNotInstalled(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	if out, _, code := service("status"); code != 0 || !strings.HasPrefix(out, "service: not installed\n") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestServiceStatusVersion(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	service("install")
	file, _ := boards.DefaultPath()
	info := filepath.Join(filepath.Dir(file), "serve.json")
	write(t, info, `{"pid":4242,"version":"1.2.3","commit":"abc123"}`, 0o644)
	t.Setenv("FAKE_PID", "4242")
	if out, _, _ := service("status"); !strings.Contains(out, "version: 1.2.3 (commit abc123)\n") {
		t.Fatalf("same pid:\n%s", out)
	}
	t.Setenv("FAKE_PID", "17")
	if out, _, _ := service("status"); !strings.Contains(out, "version: unknown (not running)\n") {
		t.Fatalf("other pid:\n%s", out)
	}
}

func TestServiceStatusBoards(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	file, _ := boards.DefaultPath()
	ticked, never, gone := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "gone")
	// Half a minute past 1h30m: the wall clock can step back a few seconds before
	// status reads it, and the age would then say 1h29m.
	when := time.Now().Add(-90*time.Minute - 30*time.Second)
	write(t, filepath.Join(ticked, ".berimbau", "runs", "serve-tick"), "error: card x: boom\nmore\n", 0o644)
	if err := os.Chtimes(filepath.Join(ticked, ".berimbau", "runs", "serve-tick"), when, when); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(never, ".berimbau"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{ticked, never, gone} {
		if _, err := boards.AddReport(file, p); err != nil {
			t.Fatal(err)
		}
	}
	out, _, code := service("status")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	stamp := when.Local().Format(time.RFC3339)
	for _, want := range []string{
		ticked + ": last tick " + stamp + " (1h30m",
		"ago) error: card x: boom\n",
		never + ": never ticked\n",
		gone + ": missing\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	jsonOut, _, _ := service("status", "--json")
	var got struct {
		Service string
		Version string
		Commit  string
		Boards  []struct{ Path, Last_tick, Result string }
	}
	if err := json.Unmarshal([]byte(jsonOut), &got); err != nil || len(got.Boards) != 3 {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if got.Service != "not installed" || got.Boards[0].Path != ticked || got.Boards[0].Last_tick != stamp ||
		got.Boards[0].Result != "error: card x: boom" || got.Boards[1].Result != "never ticked" ||
		got.Boards[2].Result != "missing" || got.Boards[2].Last_tick != "" {
		t.Fatalf("json: %+v", got)
	}
}

func TestServiceUninstallNotInstalled(t *testing.T) {
	newRepo(t)
	fakeSystemctl(t)
	if out, _, code := service("uninstall"); code != 0 || out != "not installed\n" {
		t.Fatalf("exit %d: %q", code, out)
	}
}

func TestServiceUninstallRemoves(t *testing.T) {
	newRepo(t)
	log, unit := fakeSystemctl(t)
	service("install")
	if out, _, code := service("uninstall"); code != 0 || out != "removed\n" {
		t.Fatalf("exit %d: %q", code, out)
	}
	if _, err := os.Stat(unit); err == nil {
		t.Fatal("unit is still there")
	}
	if !strings.Contains(calls(t, log), "--user disable --now berimbau.service") {
		t.Fatalf("calls:\n%s", calls(t, log))
	}
}

func TestServiceInstallTwiceChangesNothing(t *testing.T) {
	newRepo(t)
	log, _ := fakeSystemctl(t)
	service("install")
	service("install")
	if strings.Contains(calls(t, log), "restart") {
		t.Fatalf("restarted:\n%s", calls(t, log))
	}
}

func TestServiceDarwin(t *testing.T) {
	newRepo(t)
	log, unit := fakeSystemctl(t)
	defer cli.SetGOOS("darwin")()
	for _, sub := range []string{"install", "uninstall", "status"} {
		_, errOut, code := service(sub)
		if code != 1 || !strings.Contains(errOut, "not supported yet on macOS (launchd); with Homebrew, run: brew services start berimbau") {
			t.Errorf("%s: exit %d:\n%s", sub, code, errOut)
		}
	}
	if calls(t, log) != "" {
		t.Errorf("systemctl was called:\n%s", calls(t, log))
	}
	if _, err := os.Stat(unit); err == nil {
		t.Error("a unit was written")
	}
}

func TestServiceRefusedInAgent(t *testing.T) {
	newRepo(t)
	log, _ := fakeSystemctl(t)
	t.Setenv("BERIMBAU_CONTRACT", "1")
	for _, sub := range []string{"install", "uninstall", "status"} {
		_, errOut, code := service(sub)
		if code != 1 || !strings.Contains(errOut, "cannot run inside an agent") {
			t.Errorf("%s: exit %d:\n%s", sub, code, errOut)
		}
	}
	if calls(t, log) != "" {
		t.Errorf("systemctl was called:\n%s", calls(t, log))
	}
}

func TestServiceUsage(t *testing.T) {
	newRepo(t)
	log, _ := fakeSystemctl(t)
	for _, args := range [][]string{{}, {"restart"}, {"install", "status"}, {"install", "--json"}} {
		_, errOut, code := service(args...)
		if code != 1 || !strings.Contains(errOut, "usage: berimbau service install|uninstall|status") {
			t.Errorf("%v: exit %d:\n%s", args, code, errOut)
		}
	}
	if calls(t, log) != "" {
		t.Errorf("systemctl was called: %s", fmt.Sprint(calls(t, log)))
	}
}

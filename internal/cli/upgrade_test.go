package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"berimbau/internal/flow/gitrepo"
)

// buildMu keeps these tests to one go build at a time; none of them is parallel.
var buildMu sync.Mutex

// goBuild builds the cmd with ldflags into a new temp directory and returns the binary.
func goBuild(t *testing.T, ldflags string) string {
	t.Helper()
	buildMu.Lock()
	defer buildMu.Unlock()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}
	bin := filepath.Join(t.TempDir(), "berimbau")
	cmd := exec.Command(goBin, "build", "-ldflags", ldflags, "-o", bin, "./cmd/berimbau")
	cmd.Dir = "../.."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestVersionDev(t *testing.T) {
	code, out, errs := run("version")
	if code != exitOK || errs != "" || out != "berimbau dev (commit unknown)\n" {
		t.Errorf("version: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	code, out, _ = run("version", "--json")
	var v struct{ Version, Commit string }
	if err := json.Unmarshal([]byte(out), &v); err != nil || code != exitOK || v.Version == "" || v.Commit == "" {
		t.Errorf("version --json: exit %d, %q, %v", code, out, err)
	}
}

func TestVersionFromLdflags(t *testing.T) {
	if !isolate(t) {
		return
	}
	bin := goBuild(t, "-X berimbau/internal/engine.Version=1.2.3 -X berimbau/internal/engine.Commit=abc123")
	out, err := exec.Command(bin, "version").Output()
	if err != nil || string(out) != "berimbau 1.2.3 (commit abc123)\n" {
		t.Errorf("version = %q, %v", out, err)
	}
}

// TestUpgradeReleaseURLFromEnv: with no checkout the release is the source, at
// BERIMBAU_RELEASE_URL. The test binary is what would be replaced, so only the
// failing path runs: a bad checksum exits non-zero and leaves the binary alone.
func TestUpgradeReleaseURLFromEnv(t *testing.T) {
	name := fmt.Sprintf("berimbau_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	var asked atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.URL.Path)
		if r.URL.Path == "/checksums.txt" {
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("0", 64), name)
			return
		}
		fmt.Fprint(w, "not an archive")
	}))
	defer srv.Close()
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("BERIMBAU_RELEASE_URL", srv.URL)
	self, _ := os.Executable()
	before, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errs := run("upgrade")
	if code != exitInvalid || !strings.Contains(errs, "checksum mismatch") {
		t.Errorf("upgrade: exit %d, stdout %q, stderr %q", code, out, errs)
	}
	if asked.Load() == nil {
		t.Error("the release server was not asked")
	}
	after, _ := os.ReadFile(self)
	if !bytes.Equal(before, after) {
		t.Error("the running binary changed")
	}
}

func TestUpgradeHelpMentionsRelease(t *testing.T) {
	code, out, _ := run("upgrade", "--help")
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"BERIMBAU_RELEASE_URL", "checksums.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("upgrade --help lacks %q:\n%s", want, out)
		}
	}
}

func TestUpgradeRefusedInsideAgent(t *testing.T) {
	t.Setenv("BERIMBAU_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("BERIMBAU_CONTRACT", "1")
	if code, _, errs := run("upgrade", "--from", t.TempDir()); code != exitInvalid || !strings.Contains(errs, "agent") {
		t.Errorf("upgrade inside an agent: exit %d, stderr %q", code, errs)
	}
}

// fakeSystemctl puts a systemctl first on this process's PATH that logs its arguments,
// one call a line. is-active prints $FAKE_ACTIVE and, when that is empty, nothing with
// exit 1. restart also logs what installed prints for version, and exits
// $FAKE_RESTART_CODE. It returns the PATH and the log.
func fakeSystemctl(t *testing.T, installed string) (path, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" +
		"case \"$2\" in\n" +
		"is-active) [ -n \"$FAKE_ACTIVE\" ] || exit 1; echo \"$FAKE_ACTIVE\"; [ \"$FAKE_ACTIVE\" = active ] || exit 3;;\n" +
		"restart) '" + installed + "' version >> '" + log + "'; exit \"${FAKE_RESTART_CODE:-0}\";;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir + string(os.PathListSeparator) + os.Getenv("PATH"), log
}

// writeUnit writes a unit file where a process with XDG_CONFIG_HOME=xdg looks for it.
func writeUnit(t *testing.T, xdg string) {
	t.Helper()
	dir := filepath.Join(xdg, "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "berimbau.service"), []byte("[Service]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// upgradeFixture is a 0.0.1 berimbau installed in a temp directory, a 0.3.0 stub
// checkout to upgrade it from, and the environment to do it in: a temp HOME and
// XDG_CONFIG_HOME and a fake systemctl, so no upgrade reaches the person's service.
type upgradeFixture struct {
	installed, checkout, xdg, log string
	env                           []string
}

func newUpgradeFixture(t *testing.T) upgradeFixture {
	t.Helper()
	bin := goBuild(t, "-X berimbau/internal/engine.Version=0.0.1 -X berimbau/internal/engine.Commit=old")
	installed := filepath.Join(t.TempDir(), "berimbau")
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, data, 0o755); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	files := [][2]string{
		{"go.mod", "module berimbau\n"},
		{"VERSION", "0.3.0\n"},
		{"internal/engine/engine.go", "package engine\n\nvar (\n\tVersion = \"dev\"\n\tCommit  = \"unknown\"\n)\n"},
		{"cmd/berimbau/main.go", "package main\n\nimport (\n\t\"fmt\"\n\n\t\"berimbau/internal/engine\"\n)\n\nfunc main() { fmt.Printf(\"berimbau %s (commit %s)\\n\", engine.Version, engine.Commit) }\n"},
	}
	for _, f := range files {
		path, body := filepath.Join(checkout, f[0]), f[1]
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "t")
		t.Setenv("GIT_"+who+"_EMAIL", "t@example.invalid")
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"commit", "-q", "-m", "first"}, {"tag", "v0.3.0"}} {
		if out, err := gitrepo.Run(context.Background(), checkout, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	goCache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}
	path, log := fakeSystemctl(t, installed)
	xdg := t.TempDir()
	return upgradeFixture{installed: installed, checkout: checkout, xdg: xdg, log: log, env: append(os.Environ(),
		"HOME="+t.TempDir(), "XDG_CONFIG_HOME="+xdg, "PATH="+path,
		"BERIMBAU_CONFIG="+filepath.Join(t.TempDir(), "config.toml"),
		"GOCACHE="+strings.TrimSpace(string(goCache)), "GOTOOLCHAIN=local", "GOFLAGS=")}
}

// upgrade runs the installed binary's upgrade from the checkout, with env added.
func (f upgradeFixture) upgrade(t *testing.T, env ...string) (code int, stdout, stderr string) {
	t.Helper()
	buildMu.Lock()
	defer buildMu.Unlock()
	cmd := exec.Command(f.installed, "upgrade", "--from", f.checkout)
	cmd.Env = append(append([]string{}, f.env...), env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatalf("upgrade: %v", err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// calls is what the fake systemctl logged; "" when it was never run.
func (f upgradeFixture) calls(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func (f upgradeFixture) version(t *testing.T) string {
	t.Helper()
	out, err := exec.Command(f.installed, "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

const watchLine = "keeps the old version until you restart it"

// TestUpgradeOutputMentionsWatch runs a built binary's upgrade against a throwaway
// checkout, installed over a copy of itself.
func TestUpgradeOutputMentionsWatch(t *testing.T) {
	if !isolate(t) {
		return
	}
	f := newUpgradeFixture(t)
	code, out, errs := f.upgrade(t)
	if code != exitOK {
		t.Fatalf("upgrade: exit %d\n%s%s", code, out, errs)
	}
	for _, want := range []string{watchLine, "0.0.1", "0.3.0", f.installed} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// needsSystemd skips on darwin, where upgrade restarts nothing.
func needsSystemd(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("macOS has no service to restart")
	}
}

func TestUpgradeRestartsActiveService(t *testing.T) {
	if !isolate(t) {
		return
	}
	needsSystemd(t)
	f := newUpgradeFixture(t)
	writeUnit(t, f.xdg)
	code, out, errs := f.upgrade(t, "FAKE_ACTIVE=active")
	if code != exitOK || errs != "" {
		t.Fatalf("upgrade: exit %d\n%s%s", code, out, errs)
	}
	// The version logged at restart time shows the swap came first.
	want := "--user is-active berimbau.service\n--user restart berimbau.service\nberimbau 0.3.0 ("
	if got := f.calls(t); !strings.HasPrefix(got, want) || strings.Count(got, "restart") != 1 {
		t.Errorf("calls %q, want one starting %q", got, want)
	}
	for _, want := range []string{"restarted berimbau.service", watchLine} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

func TestUpgradeLeavesInactiveService(t *testing.T) {
	if !isolate(t) {
		return
	}
	needsSystemd(t)
	for _, state := range []string{"inactive", "failed", "activating"} {
		t.Run(state, func(t *testing.T) {
			f := newUpgradeFixture(t)
			writeUnit(t, f.xdg)
			code, out, errs := f.upgrade(t, "FAKE_ACTIVE="+state)
			if code != exitOK || errs != "" {
				t.Fatalf("upgrade: exit %d\n%s%s", code, out, errs)
			}
			if got := f.calls(t); got != "--user is-active berimbau.service\n" {
				t.Errorf("calls %q, want is-active only", got)
			}
			if strings.Contains(out, "restarted") {
				t.Errorf("the output says restarted:\n%s", out)
			}
		})
	}
}

func TestUpgradeWithoutService(t *testing.T) {
	if !isolate(t) {
		return
	}
	f := newUpgradeFixture(t)
	code, out, errs := f.upgrade(t, "FAKE_ACTIVE=active")
	if code != exitOK || errs != "" || strings.Contains(out, "restarted") {
		t.Fatalf("upgrade: exit %d\n%s%s", code, out, errs)
	}
	if got := f.calls(t); got != "" {
		t.Errorf("systemctl was called with no unit file: %q", got)
	}
}

func TestUpgradeFailedRestartExitsNonZero(t *testing.T) {
	if !isolate(t) {
		return
	}
	needsSystemd(t)
	f := newUpgradeFixture(t)
	writeUnit(t, f.xdg)
	code, out, errs := f.upgrade(t, "FAKE_ACTIVE=active", "FAKE_RESTART_CODE=1")
	if code == exitOK {
		t.Errorf("exit 0 after a failed restart:\n%s%s", out, errs)
	}
	for _, want := range []string{"not restarted", "run: systemctl --user restart berimbau.service"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errs)
		}
	}
	if strings.Contains(out, "restarted berimbau.service") || !strings.Contains(out, watchLine) {
		t.Errorf("stdout:\n%s", out)
	}
	if v := f.version(t); !strings.HasPrefix(v, "berimbau 0.3.0 ") {
		t.Errorf("the installed binary says %q", v)
	}
}

func TestUpgradeUnknownServiceState(t *testing.T) {
	if !isolate(t) {
		return
	}
	needsSystemd(t)
	f := newUpgradeFixture(t)
	writeUnit(t, f.xdg)
	code, out, errs := f.upgrade(t, "FAKE_ACTIVE=")
	if code == exitOK || !strings.Contains(errs, "run: systemctl --user restart berimbau.service") {
		t.Errorf("upgrade: exit %d\n%s%s", code, out, errs)
	}
	if got := f.calls(t); got != "--user is-active berimbau.service\n" {
		t.Errorf("calls %q, want is-active only", got)
	}
	if v := f.version(t); !strings.HasPrefix(v, "berimbau 0.3.0 ") {
		t.Errorf("the installed binary says %q", v)
	}
}

func TestUpgradeFailureRestartsNothing(t *testing.T) {
	if !isolate(t) {
		return
	}
	f := newUpgradeFixture(t)
	writeUnit(t, f.xdg)
	if err := os.WriteFile(filepath.Join(f.checkout, "untracked"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := f.upgrade(t, "FAKE_ACTIVE=active")
	if code == exitOK {
		t.Errorf("upgrade from a dirty checkout: exit 0\n%s%s", out, errs)
	}
	if got := f.calls(t); got != "" {
		t.Errorf("systemctl was called: %q", got)
	}
}

func TestRestartServiceSkipsDarwin(t *testing.T) {
	path, log := fakeSystemctl(t, "/nonexistent")
	xdg := t.TempDir()
	writeUnit(t, xdg)
	t.Setenv("PATH", path)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FAKE_ACTIVE", "active")
	old := goos
	goos = "darwin"
	defer func() { goos = old }()
	var out bytes.Buffer
	if err := restartService(context.Background(), &out); err != nil || out.Len() != 0 {
		t.Errorf("restartService on darwin: %v, %q", err, out.String())
	}
	if data, err := os.ReadFile(log); !os.IsNotExist(err) {
		t.Errorf("systemctl was called on darwin: %q, %v", data, err)
	}
}

func TestHelpListsVersionAndUpgrade(t *testing.T) {
	_, overview, _ := run("help")
	for _, name := range []string{"version", "upgrade"} {
		if !strings.Contains(overview, "berimbau "+name) {
			t.Errorf("the overview lists no %s", name)
		}
		code, out, _ := run("help", name)
		if code != exitOK || !strings.HasPrefix(out, "usage: berimbau "+name) {
			t.Errorf("help %s: exit %d, %q", name, code, out)
		}
	}
}

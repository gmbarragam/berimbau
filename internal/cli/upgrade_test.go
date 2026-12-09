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

// TestUpgradeOutputMentionsWatch runs a built binary's upgrade against a throwaway
// checkout, installed over a copy of itself.
func TestUpgradeOutputMentionsWatch(t *testing.T) {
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
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"commit", "-q", "-m", "first"}} {
		if out, err := gitrepo.Run(context.Background(), checkout, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	goCache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Skip("no go toolchain on PATH")
	}

	buildMu.Lock()
	defer buildMu.Unlock()
	cmd := exec.Command(installed, "upgrade", "--from", checkout)
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "BERIMBAU_CONFIG="+filepath.Join(t.TempDir(), "config.toml"),
		"GOCACHE="+strings.TrimSpace(string(goCache)), "GOTOOLCHAIN=local", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("upgrade: %v\n%s", err, out)
	}
	for _, want := range []string{"keeps the old version until you restart it", "0.0.1", "0.3.0", installed} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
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

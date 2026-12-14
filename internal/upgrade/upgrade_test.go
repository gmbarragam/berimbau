package upgrade_test

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/upgrade"
)

// None of these tests runs in parallel: each go build is the only one running.

const fakeMain = `package main

import (
	"fmt"
	"os"

	"berimbau/internal/engine"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Printf("berimbau %s (commit %s)\n", engine.Version, engine.Commit)
	}
}
`

const fakeEngine = "package engine\n\nvar (\n\tVersion = \"dev\"\n\tCommit  = \"unknown\"\n)\n"

func run(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// isolate gives the test its own HOME and git identity, and keeps the go build cache.
func isolate(t *testing.T) {
	t.Helper()
	cache := run(t, "", "go", "env", "GOCACHE")
	t.Setenv("GOCACHE", cache)
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "")
	t.Setenv("HOME", t.TempDir())
	// go leaves a telemetry process writing under the config dir after it exits, so
	// the directory is removed with retries, not by t.TempDir.
	xdg, err := os.MkdirTemp("", "berimbau-upgrade-xdg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for range 20 {
			if os.RemoveAll(xdg) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "t")
		t.Setenv("GIT_"+who+"_EMAIL", "t@example.invalid")
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// module is a throwaway berimbau module committed on main and tagged as the release
// v<version>, and its HEAD.
func module(t *testing.T, version string) (dir, head string) {
	t.Helper()
	dir = t.TempDir()
	write(t, filepath.Join(dir, "go.mod"), "module berimbau\n")
	write(t, filepath.Join(dir, "cmd/berimbau/main.go"), fakeMain)
	write(t, filepath.Join(dir, "internal/engine/engine.go"), fakeEngine)
	run(t, dir, "git", "init", "-q", "-b", "main")
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-q", "-m", "first")
	run(t, dir, "git", "tag", "v"+version)
	return dir, run(t, dir, "git", "rev-parse", "HEAD")
}

func commit(t *testing.T, dir, subject string) (head string) {
	t.Helper()
	run(t, dir, "git", "commit", "-q", "--allow-empty", "-m", subject)
	return run(t, dir, "git", "rev-parse", "HEAD")
}

// TestUpgradeVersionsEachCommit: a release tag's commit is the release; a later commit
// counts the commits since and names itself. A tag with a suffix is no release.
func TestUpgradeVersionsEachCommit(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	installed := install(t)
	build := func(want string) {
		t.Helper()
		res, err := upgrade.Run(context.Background(), opts(installed, dir))
		if err != nil {
			t.Fatal(err)
		}
		if res.Version != want {
			t.Errorf("version = %q, want %q", res.Version, want)
		}
	}
	first := commit(t, dir, "one")
	build("0.3.0-1-g" + first[:12])
	second := commit(t, dir, "two")
	run(t, dir, "git", "tag", "v9.0.0-rc1")
	build("0.3.0-2-g" + second[:12])
	run(t, dir, "git", "tag", "v0.4.0")
	build("0.4.0")
}

func TestUpgradeRefusesCheckoutWithoutReleaseTag(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	run(t, dir, "git", "tag", "-d", "v0.3.0")
	installed := install(t)
	_, err := upgrade.Run(context.Background(), opts(installed, dir))
	if err == nil || !strings.Contains(err.Error(), "release tag") {
		t.Fatalf("err = %v, want it to ask for a release tag", err)
	}
	untouched(t, installed)
}

const oldScript = "#!/bin/sh\necho old\n"

// install writes the old fake binary into a fresh install directory.
func install(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "berimbau")
	write(t, path, oldScript)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func untouched(t *testing.T, installed string) {
	t.Helper()
	got, err := os.ReadFile(installed)
	if err != nil || string(got) != oldScript {
		t.Errorf("the installed binary changed: %q, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(installed))
	if len(entries) != 1 {
		t.Errorf("the install directory holds %d entries, want only the binary", len(entries))
	}
}

func opts(installed, from string) upgrade.Options {
	return upgrade.Options{From: from, Installed: installed, RecordPath: filepath.Join(filepath.Dir(installed)+"-state", "upgrade-from")}
}

func TestUpgradeInstallsFromFlagCheckout(t *testing.T) {
	isolate(t)
	dir, head := module(t, "0.3.0")
	installed := install(t)
	var out bytes.Buffer
	o := opts(installed, dir)
	o.Out = &out
	res, err := upgrade.Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != "0.3.0" || res.Commit != head || res.Installed != installed || res.Checkout != dir {
		t.Errorf("result %+v", res)
	}
	if got, want := run(t, "", installed, "version"), "berimbau 0.3.0 (commit "+head+")"; got != want {
		t.Errorf("version = %q, want %q", got, want)
	}
	if entries, _ := os.ReadDir(filepath.Dir(installed)); len(entries) != 1 {
		t.Errorf("the install directory holds %d entries", len(entries))
	}
}

func TestUpgradeRefusesDirtyCheckout(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	write(t, filepath.Join(dir, "go.mod"), "module berimbau\n\n")
	installed := install(t)
	_, err := upgrade.Run(context.Background(), opts(installed, dir))
	if err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("err = %v, want local changes", err)
	}
	untouched(t, installed)
}

func TestUpgradeRefusesUntrackedFile(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	write(t, filepath.Join(dir, "scratch.txt"), "x")
	installed := install(t)
	_, err := upgrade.Run(context.Background(), opts(installed, dir))
	if err == nil || !strings.Contains(err.Error(), "local changes") {
		t.Fatalf("err = %v, want local changes", err)
	}
	untouched(t, installed)
}

func TestUpgradeRefusesNotOnMain(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	run(t, dir, "git", "checkout", "-q", "-b", "topic")
	installed := install(t)
	_, err := upgrade.Run(context.Background(), opts(installed, dir))
	if err == nil || !strings.Contains(err.Error(), "main") {
		t.Fatalf("err = %v, want it to name main", err)
	}
	untouched(t, installed)
}

func TestUpgradeRefusesNonBerimbauCheckout(t *testing.T) {
	isolate(t)
	other := t.TempDir()
	write(t, filepath.Join(other, "go.mod"), "module other\n")
	write(t, filepath.Join(other, "VERSION"), "0.1.0\n")
	installed := install(t)
	for _, dir := range []string{t.TempDir(), other} {
		if _, err := upgrade.Run(context.Background(), opts(installed, dir)); err == nil {
			t.Errorf("%s: no error", dir)
		}
		untouched(t, installed)
	}
}

func TestUpgradeWithoutFromAndNothingRecorded(t *testing.T) {
	isolate(t)
	installed := install(t)
	// With no checkout the release is the source; this one is not there.
	url, _ := serve(t, nil, "", http.StatusNotFound)
	o := opts(installed, "")
	o.ReleaseURL = url
	_, err := upgrade.Run(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "checksums.txt") {
		t.Fatalf("err = %v, want a release error about checksums.txt", err)
	}
	untouched(t, installed)
}

func TestUpgradeRecordsFirstCheckoutOnly(t *testing.T) {
	isolate(t)
	a, headA := module(t, "0.3.0")
	b, _ := module(t, "0.4.0")
	installed := install(t)
	o := opts(installed, a)
	if _, err := upgrade.Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	o.From = b
	if _, err := upgrade.Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(o.RecordPath)
	if err != nil || strings.TrimSpace(string(raw)) != a {
		t.Fatalf("record = %q, %v, want %s", raw, err, a)
	}
	o.From = ""
	res, err := upgrade.Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Checkout != a || res.Commit != headA {
		t.Errorf("a run with no From used %+v, want checkout %s", res, a)
	}
}

func TestUpgradeKeepsOldBinaryForOpenProcess(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	installed := install(t)
	write(t, installed, "#!/bin/sh\nsleep 3\necho old\n")
	if err := os.Chmod(installed, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	proc := exec.Command(installed)
	proc.Stdout = &out
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		proc.Process.Signal(syscall.SIGKILL)
		proc.Wait()
	})
	time.Sleep(200 * time.Millisecond)
	if _, err := upgrade.Run(context.Background(), opts(installed, dir)); err != nil {
		t.Fatal(err)
	}
	if err := proc.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "old" {
		t.Errorf("the running process printed %q, want old", got)
	}
	if got := run(t, "", installed, "version"); !strings.HasPrefix(got, "berimbau 0.3.0") {
		t.Errorf("the installed file runs as %q", got)
	}
}

func TestUpgradeFailedVerifyLeavesInstalled(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	write(t, filepath.Join(dir, "cmd/berimbau/main.go"), "package main\n\nimport \"os\"\n\nfunc main() { println(\"garbage\"); os.Exit(1) }\n")
	run(t, dir, "git", "commit", "-q", "-am", "broken version")
	installed := install(t)
	if _, err := upgrade.Run(context.Background(), opts(installed, dir)); err == nil {
		t.Fatal("no error")
	}
	untouched(t, installed)
}

func TestUpgradeBuildFailureLeavesInstalled(t *testing.T) {
	isolate(t)
	dir, _ := module(t, "0.3.0")
	write(t, filepath.Join(dir, "cmd/berimbau/main.go"), "package main\n\nfunc main( {\n")
	run(t, dir, "git", "commit", "-q", "-am", "syntax error")
	installed := install(t)
	_, err := upgrade.Run(context.Background(), opts(installed, dir))
	if err == nil || !strings.Contains(err.Error(), "main.go") {
		t.Fatalf("err = %v, want go build's output", err)
	}
	untouched(t, installed)
}

func TestUpgradePullsWhenOriginExists(t *testing.T) {
	isolate(t)
	origin, _ := module(t, "0.3.0")
	clone := filepath.Join(t.TempDir(), "clone")
	run(t, "", "git", "clone", "-q", origin, clone)
	want := commit(t, origin, "newer")
	run(t, origin, "git", "tag", "v0.5.0") // the pull brings the tag
	installed := install(t)
	res, err := upgrade.Run(context.Background(), opts(installed, clone))
	if err != nil {
		t.Fatal(err)
	}
	if res.Commit != want || res.Version != "0.5.0" {
		t.Errorf("built %s %s, want 0.5.0 %s", res.Version, res.Commit, want)
	}
}

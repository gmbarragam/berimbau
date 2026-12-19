package scripts

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// frozenVersion is a version no release will ever have, so it never has a tag.
const frozenVersion = "0.0.1"

// freezeRelease runs scripts/freeze-release, from script, and returns its exit status and stderr.
func freezeRelease(t *testing.T, script string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	err := cmd.Run()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), errOut.String()
}

// folderHashes is path, mode and content hash of every file under dir.
func folderHashes(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[rel] = fmt.Sprintf("%v %x", info.Mode(), sha256.Sum256(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

var (
	twiceOnce         sync.Once
	twiceA, twiceB    string
	twiceErr          string
	twiceCode         int
	staleSeededInOutB = "stale"
)

// freezeTwice runs the script twice into two directories, the second holding a stale file first,
// once for the tests that read them.
func freezeTwice(t *testing.T) (a, b string) {
	t.Helper()
	twiceOnce.Do(func() {
		top, err := os.MkdirTemp("", "freeze-release-test")
		if err != nil {
			t.Fatal(err)
		}
		sharedDirs = append(sharedDirs, top)
		twiceA, twiceB = filepath.Join(top, "a"), filepath.Join(top, "b")
		if err := os.MkdirAll(twiceB, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(twiceB, staleSeededInOutB), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, out := range []string{twiceA, twiceB} {
			if twiceCode, twiceErr = freezeRelease(t, "freeze-release", "--out", out, frozenVersion); twiceCode != 0 {
				return
			}
		}
	})
	if twiceCode != 0 {
		t.Fatalf("freeze-release exit %d: %s", twiceCode, twiceErr)
	}
	return twiceA, twiceB
}

func TestFreezeReleaseIsDeterministic(t *testing.T) {
	a, b := freezeTwice(t)
	ha, hb := folderHashes(t, a), folderHashes(t, b)
	for _, want := range []string{"README.md", "config.toml", "cli.txt", "commit", "project/gitignore", "project/README.md"} {
		if _, ok := ha[want]; !ok {
			t.Errorf("the folder has no %s: %v", want, ha)
		}
	}
	for path, h := range ha {
		if hb[path] != h {
			t.Errorf("%s differs between two runs: %q and %q", path, h, hb[path])
		}
	}
	for path := range hb {
		if _, ok := ha[path]; !ok {
			t.Errorf("%s is only in the second run", path)
		}
	}
	if !strings.Contains(ha["project/.berimbau/checks/tests"], "-rwx") {
		t.Errorf("the checks lost their executable bit: %s", ha["project/.berimbau/checks/tests"])
	}
	if len(ha) < 30 {
		t.Errorf("the folder has %d files, want the board and its store", len(ha))
	}
}

func TestFreezeReleaseReplacesFolder(t *testing.T) {
	_, b := freezeTwice(t)
	if _, err := os.Stat(filepath.Join(b, staleSeededInOutB)); !os.IsNotExist(err) {
		t.Errorf("the stale file is still in the folder: %v", err)
	}
}

func TestFreezeReleaseRefusesBadVersion(t *testing.T) {
	// A repository of its own, holding a copy of the script and the tag v1.2.3.
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("freeze-release")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(repo, "scripts", "freeze-release")
	if err := os.WriteFile(script, data, 0o644); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "x")
	git("tag", "v1.2.3")

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no argument", nil, "one version"},
		{"two numbers", []string{"1.2"}, "not X.Y.Z"},
		{"a v prefix", []string{"v1.2.3"}, "not X.Y.Z"},
		{"four numbers", []string{"1.2.3.4"}, "not X.Y.Z"},
		{"a letter", []string{"1.2.x"}, "not X.Y.Z"},
		{"a tagged version", []string{"1.2.3"}, "v1.2.3 is tagged"},
		{"a tagged version with --out", []string{"--out", filepath.Join(repo, "out"), "1.2.3"}, "v1.2.3 is tagged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stderr := freezeRelease(t, script, c.args...)
			if code == 0 || !strings.Contains(stderr, c.want) {
				t.Errorf("exit %d, stderr %q, want a failure saying %q", code, stderr, c.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(repo, "testdata")); !os.IsNotExist(err) {
		t.Errorf("a refused version wrote testdata: %v", err)
	}
}

// TestReleaseCheckNamesFreeze runs release-check in a repository of its own, with a freeze-release
// that writes a known folder and a go that does nothing: only the freeze step is under test.
func TestReleaseCheckNamesFreeze(t *testing.T) {
	data, err := os.ReadFile("release-check")
	if err != nil {
		t.Fatal(err)
	}
	const stub = "#!/bin/sh\nout=$2\nmkdir -p \"$out\"\necho frozen >\"$out/file\"\n"
	repo, bin := t.TempDir(), t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(repo, "scripts", "release-check"), string(data))
	write(filepath.Join(repo, "scripts", "freeze-release"), stub)
	write(filepath.Join(repo, "VERSION"), "7.8.9\n")
	write(filepath.Join(bin, "go"), "#!/bin/sh\nexit 0\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	const message = "release-check: testdata/compat/v7.8.9 is missing or stale; run scripts/freeze-release 7.8.9 and commit the folder"
	folder := filepath.Join(repo, "testdata", "compat", "v7.8.9", "file")
	check := func() string {
		t.Helper()
		cmd := exec.Command("sh", "scripts/release-check")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, _ := cmd.CombinedOutput() // it fails later, at the dist/ the stub go did not build
		return string(out)
	}
	if out := check(); !strings.Contains(out, message) {
		t.Errorf("no folder: %q, want %q", out, message)
	}
	write(folder, "frozen\n")
	if out := check(); strings.Contains(out, "freeze-release") || strings.Contains(out, "stale") {
		t.Errorf("a current folder: %q", out)
	}
	write(folder, "frozeN\n")
	if out := check(); !strings.Contains(out, message) {
		t.Errorf("a changed byte: %q, want %q", out, message)
	}
	// A published version is the Go test's: a tag skips this step.
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "x"}, {"tag", "v7.8.9"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out := check(); strings.Contains(out, "stale") {
		t.Errorf("a tagged version: %q", out)
	}
}

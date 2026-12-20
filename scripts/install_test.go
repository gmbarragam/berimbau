package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const installVersionLine = "berimbau 9.9.9 (commit test)"

const installBinary = "#!/bin/sh\n[ \"$1\" = version ] && echo '" + installVersionLine + "'\nexit 0\n"

// release is a fake release server: a directory of files and a log of the paths asked for.
type release struct {
	dir string
	url string

	mu       sync.Mutex
	requests []string
}

func (r *release) log() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

func tarGz(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "berimbau", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// fakeRelease serves berimbau_<goos>_<goarch>.tar.gz and a checksums.txt over http on 127.0.0.1.
// sum, when not empty, replaces the real sha256 in checksums.txt.
func fakeRelease(t *testing.T, goos, goarch, sum string) *release {
	t.Helper()
	return releaseOf(t, goos, goarch, sum, installBinary)
}

// releaseOf is fakeRelease with binary as the berimbau in the archive.
func releaseOf(t *testing.T, goos, goarch, sum, binary string) *release {
	t.Helper()
	r := &release{dir: t.TempDir()}
	name := "berimbau_" + goos + "_" + goarch + ".tar.gz"
	archive := tarGz(t, binary)
	if sum == "" {
		h := sha256.Sum256(archive)
		sum = hex.EncodeToString(h[:])
	}
	for file, data := range map[string][]byte{name: archive, "checksums.txt": []byte(sum + "  " + name + "\n")} {
		if err := os.WriteFile(filepath.Join(r.dir, file), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := http.FileServer(http.Dir(r.dir))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, req.URL.Path)
		r.mu.Unlock()
		files.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

func hostRelease(t *testing.T, sum string) *release {
	t.Helper()
	return fakeRelease(t, runtime.GOOS, runtime.GOARCH, sum)
}

// tools is a PATH directory holding only what install.sh may use, so a case can leave one out.
// Its sync only exits 0: the real one flushes every file system, so beside the rest of the
// gate it outlasts a case's deadline.
func tools(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if n == "sync" {
			if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		p, err := exec.LookPath(n)
		if err != nil {
			continue
		}
		if err := os.Symlink(p, filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var installTools = []string{"sh", "env", "uname", "mktemp", "tar", "gzip", "cp", "chmod", "sync", "mv", "mkdir", "rm", "curl", "wget", "perl"}

func needSum(t *testing.T) {
	t.Helper()
	for _, n := range []string{"sha256sum", "shasum"} {
		if _, err := exec.LookPath(n); err == nil {
			return
		}
	}
	t.Skip("no sha256sum or shasum")
}

func needCurl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
}

// uname makes a stub uname that prints os for -s and machine for -m.
func unameStub(t *testing.T, osName, machine string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in -s) echo " + osName + ";; -m) echo " + machine + ";; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runInstall runs sh install.sh with HOME and BERIMBAU_BIN_DIR in a temp dir; env entries
// (KEY=value) override or add. It returns the bin dir, stdout and stderr, and the exit code.
type result struct {
	bin, stdout, stderr string
	code                int
}

func (r result) all() string { return r.stdout + r.stderr }

func runInstall(t *testing.T, rel *release, env ...string) result {
	t.Helper()
	home := t.TempDir()
	bin := t.TempDir()
	vars := map[string]string{
		"HOME":                 home,
		"BERIMBAU_BIN_DIR":     bin,
		"BERIMBAU_RELEASE_URL": rel.url,
		"PATH":                 tools(t, append(installTools, "sha256sum", "shasum")...),
	}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		if v == "-" {
			delete(vars, k)
			continue
		}
		vars[k] = v
	}
	cmd := exec.Command("sh", "../install.sh")
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	// A session with no controlling terminal: the developer's is never asked.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("sh install.sh: %v", err)
	}
	t.Logf("install.sh: exit %d\n%s%s", cmd.ProcessState.ExitCode(), out.String(), errb.String())
	return result{bin: bin, stdout: out.String(), stderr: errb.String(), code: cmd.ProcessState.ExitCode()}
}

func TestInstallPutsBinaryInPlace(t *testing.T) {
	needSum(t)
	needCurl(t)
	r := runInstall(t, hostRelease(t, ""))
	if r.code != 0 {
		t.Fatalf("exit %d, want 0", r.code)
	}
	path := filepath.Join(r.bin, "berimbau")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Errorf("mode %v is not executable", info.Mode())
	}
	out, err := exec.Command(path, "version").Output()
	if err != nil || strings.TrimSpace(string(out)) != installVersionLine {
		t.Errorf("berimbau version: %q, %v", out, err)
	}
	if !strings.Contains(r.stdout, installVersionLine) || !strings.Contains(r.stdout, "berimbau init") {
		t.Errorf("output lacks the version line or the next step:\n%s", r.stdout)
	}
}

// TestInstallSyncsBeforeTheRename: at the sync the new program is whole beside its
// place, and not yet in it.
func TestInstallSyncsBeforeTheRename(t *testing.T) {
	needSum(t)
	needCurl(t)
	bin, stub := t.TempDir(), t.TempDir()
	seen := filepath.Join(stub, "seen")
	script := "#!/bin/sh\nfor f in " + bin + "/.* " + bin + "/*; do if [ -f \"$f\" ] && [ -x \"$f\" ]; then echo \"${f##*/} $(\"$f\" version)\" >>" + seen + "; fi; done\n"
	if err := os.WriteFile(filepath.Join(stub, "sync"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, hostRelease(t, ""), "BERIMBAU_BIN_DIR="+bin, "PATH="+stub+":"+tools(t, append(installTools, "sha256sum", "shasum")...))
	if r.code != 0 {
		t.Fatalf("exit %d, want 0", r.code)
	}
	b, _ := os.ReadFile(seen)
	name, version, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	if version != installVersionLine || name == "berimbau" {
		t.Errorf("at the sync: %q, want the new program under another name", b)
	}
}

func TestInstallWithoutSyncWarnsAndGoesOn(t *testing.T) {
	needSum(t)
	needCurl(t)
	names := slices.DeleteFunc(append(slices.Clone(installTools), "sha256sum", "shasum"), func(n string) bool { return n == "sync" })
	r := runInstall(t, hostRelease(t, ""), "PATH="+tools(t, names...))
	if r.code != 0 || !strings.Contains(r.stderr, "sync failed") {
		t.Errorf("exit %d, stderr %q, want 0 and a warning", r.code, r.stderr)
	}
}

func TestInstallRefusesWrongChecksum(t *testing.T) {
	needSum(t)
	needCurl(t)
	r := runInstall(t, hostRelease(t, strings.Repeat("0", 64)))
	if r.code == 0 || !strings.Contains(r.stderr, "checksum mismatch") {
		t.Errorf("exit %d stderr %q, want non-zero and checksum mismatch", r.code, r.stderr)
	}
	wantEmpty(t, r.bin)
}

func TestInstallWrongChecksumKeepsOldBinary(t *testing.T) {
	needSum(t)
	needCurl(t)
	bin := t.TempDir()
	old := filepath.Join(bin, "berimbau")
	if err := os.WriteFile(old, []byte("old bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, hostRelease(t, strings.Repeat("0", 64)), "BERIMBAU_BIN_DIR="+bin)
	if r.code == 0 {
		t.Error("exit 0, want non-zero")
	}
	got, err := os.ReadFile(old)
	if err != nil || string(got) != "old bytes" {
		t.Errorf("old binary now %q, %v", got, err)
	}
	if left, _ := os.ReadDir(bin); len(left) != 1 {
		t.Errorf("bin dir holds %v, want only berimbau", left)
	}
}

func TestInstallReplacesOldBinary(t *testing.T) {
	needSum(t)
	needCurl(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "berimbau"), []byte("old bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, hostRelease(t, ""), "BERIMBAU_BIN_DIR="+bin)
	if r.code != 0 {
		t.Fatalf("exit %d, want 0", r.code)
	}
	got, err := os.ReadFile(filepath.Join(bin, "berimbau"))
	if err != nil || string(got) != installBinary {
		t.Errorf("binary is %q, %v; want the new one", got, err)
	}
	info, _ := os.Stat(filepath.Join(bin, "berimbau"))
	if info.Mode().Perm() != 0o755 {
		t.Errorf("mode %v, want 0755", info.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(bin, ".berimbau.new.*")); len(left) > 0 {
		t.Errorf("temp files left: %v", left)
	}
}

func TestInstallDefaultsToHomeLocalBin(t *testing.T) {
	needSum(t)
	needCurl(t)
	home := t.TempDir()
	r := runInstall(t, hostRelease(t, ""), "BERIMBAU_BIN_DIR=-", "HOME="+home)
	if r.code != 0 {
		t.Fatalf("exit %d, want 0", r.code)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "berimbau")); err != nil {
		t.Error(err)
	}
}

func TestInstallSaysWhenBinDirNotOnPath(t *testing.T) {
	needSum(t)
	needCurl(t)
	rel := hostRelease(t, "")
	r := runInstall(t, rel)
	if r.code != 0 || !strings.Contains(r.all(), "not on your PATH") {
		t.Errorf("exit %d, want 0 and 'not on your PATH':\n%s", r.code, r.all())
	}
	if !strings.HasSuffix(r.stdout, "Next: cd <your project> && "+filepath.Join(r.bin, "berimbau")+" init\n") {
		t.Errorf("the hint lacks the full path:\n%s", r.stdout)
	}
	bin := t.TempDir()
	on := tools(t, append(installTools, "sha256sum", "shasum")...)
	r = runInstall(t, rel, "BERIMBAU_BIN_DIR="+bin, "PATH="+bin+":"+on)
	if r.code != 0 || strings.Contains(r.all(), "not on your PATH") {
		t.Errorf("exit %d, want 0 and no PATH warning:\n%s", r.code, r.all())
	}
	if !strings.HasSuffix(r.stdout, "Next: cd <your project> && berimbau init\n") {
		t.Errorf("the hint is not the bare command:\n%s", r.stdout)
	}
}

func TestInstallRefusesUnsupportedPlatform(t *testing.T) {
	needSum(t)
	needCurl(t)
	for _, c := range [][2]string{{"FreeBSD", "amd64"}, {"Linux", "riscv64"}} {
		rel := hostRelease(t, "")
		stub := unameStub(t, c[0], c[1])
		on := tools(t, append(installTools, "sha256sum", "shasum")...)
		r := runInstall(t, rel, "PATH="+stub+":"+on)
		if r.code != 1 {
			t.Errorf("%v: exit %d, want 1", c, r.code)
		}
		for _, want := range []string{"linux", "darwin", "amd64", "arm64"} {
			if !strings.Contains(r.stderr, want) {
				t.Errorf("%v: stderr lacks %q: %s", c, want, r.stderr)
			}
		}
		if n := len(rel.log()); n != 0 {
			t.Errorf("%v: %d requests, want 0", c, n)
		}
		wantEmpty(t, r.bin)
	}
}

func TestInstallMissingChecksumLine(t *testing.T) {
	needSum(t)
	needCurl(t)
	rel := hostRelease(t, "")
	if err := os.WriteFile(filepath.Join(rel.dir, "checksums.txt"), []byte(strings.Repeat("a", 64)+"  berimbau_other.tar.gz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, rel)
	if r.code == 0 {
		t.Error("exit 0, want non-zero")
	}
	wantEmpty(t, r.bin)
}

func TestInstallMissingArchive(t *testing.T) {
	needSum(t)
	needCurl(t)
	rel := hostRelease(t, "")
	name := "berimbau_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	if err := os.Remove(filepath.Join(rel.dir, name)); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, rel)
	if r.code == 0 || !strings.Contains(r.stderr, rel.url+"/"+name) {
		t.Errorf("exit %d stderr %q, want non-zero naming the URL", r.code, r.stderr)
	}
	wantEmpty(t, r.bin)
}

func TestInstallEmptyChecksums(t *testing.T) {
	needSum(t)
	needCurl(t)
	rel := hostRelease(t, "")
	if err := os.WriteFile(filepath.Join(rel.dir, "checksums.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, rel)
	if r.code == 0 {
		t.Error("exit 0, want non-zero")
	}
	wantEmpty(t, r.bin)
}

func TestInstallMapsMachineNames(t *testing.T) {
	needSum(t)
	needCurl(t)
	for _, c := range []struct{ os, machine, file string }{
		{"Darwin", "arm64", "berimbau_darwin_arm64.tar.gz"},
		{"Linux", "x86_64", "berimbau_linux_amd64.tar.gz"},
		{"Linux", "aarch64", "berimbau_linux_arm64.tar.gz"},
	} {
		goos, goarch, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(c.file, "berimbau_"), ".tar.gz"), "_")
		rel := fakeRelease(t, goos, goarch, "")
		stub := unameStub(t, c.os, c.machine)
		on := tools(t, append(installTools, "sha256sum", "shasum")...)
		r := runInstall(t, rel, "PATH="+stub+":"+on)
		if r.code != 0 {
			t.Errorf("%s/%s: exit %d", c.os, c.machine, r.code)
		}
		found := false
		for _, p := range rel.log() {
			found = found || p == "/"+c.file
		}
		if !found {
			t.Errorf("%s/%s: requests %v lack %s", c.os, c.machine, rel.log(), c.file)
		}
	}
}

func TestInstallUsesShasumWhenNoSha256sum(t *testing.T) {
	if _, err := exec.LookPath("shasum"); err != nil {
		t.Skip("no shasum")
	}
	needCurl(t)
	on := tools(t, append(installTools, "shasum")...)
	r := runInstall(t, hostRelease(t, ""), "PATH="+on)
	if r.code != 0 {
		t.Errorf("exit %d, want 0", r.code)
	}
	if _, err := os.Stat(filepath.Join(r.bin, "berimbau")); err != nil {
		t.Error(err)
	}
}

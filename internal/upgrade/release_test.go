package upgrade_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"berimbau/internal/upgrade"
)

func archiveName() string {
	return fmt.Sprintf("berimbau_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
}

// tarGz holds the named files, each executable.
func tarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sumOf(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// serve serves the archive and a checksums.txt body; archiveStatus 0 means 200.
func serve(t *testing.T, archive []byte, checksums string, archiveStatus int) (url string, hits *atomic.Int32) {
	t.Helper()
	hits = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/checksums.txt":
			fmt.Fprint(w, checksums)
		case "/" + archiveName():
			if archiveStatus != 0 {
				http.Error(w, "gone", archiveStatus)
				return
			}
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, hits
}

// fakeRelease serves a release whose berimbau prints version; sum overrides the
// archive's sha256 in checksums.txt when not empty.
func fakeRelease(t *testing.T, version, sum string) string {
	t.Helper()
	script := "#!/bin/sh\necho 'berimbau " + version + " (commit abc123)'\n"
	return fakeScriptRelease(t, script, sum)
}

func fakeScriptRelease(t *testing.T, script, sum string) string {
	t.Helper()
	archive := tarGz(t, map[string]string{"berimbau": script})
	if sum == "" {
		sum = sumOf(archive)
	}
	url, _ := serve(t, archive, sum+"  "+archiveName()+"\n", 0)
	return url
}

func releaseOpts(installed, url string) upgrade.Options {
	o := opts(installed, "")
	o.ReleaseURL = url
	o.Current = "berimbau 0.0.1 (commit old)"
	return o
}

func TestReleaseReplacesBinary(t *testing.T) {
	installed := install(t)
	var out bytes.Buffer
	o := releaseOpts(installed, fakeRelease(t, "9.9.9", ""))
	o.Out = &out
	res, err := upgrade.Run(context.Background(), o)
	if err != nil {
		t.Fatalf("err = %v\n%s", err, out.String())
	}
	if res.Version != "9.9.9" || res.Commit != "abc123" || res.Installed != installed || res.Checkout != "" || res.Current {
		t.Errorf("result = %+v", res)
	}
	got, err := exec.Command(installed, "version").Output()
	if err != nil || !strings.Contains(string(got), "9.9.9") {
		t.Errorf("installed version = %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(installed)); len(entries) != 1 {
		t.Errorf("the install directory holds %d entries, want only the binary", len(entries))
	}
	if _, err := os.Stat(o.RecordPath); err == nil {
		t.Error("the release path recorded a checkout")
	}
}

func TestReleaseWrongChecksumKeepsOldBinary(t *testing.T) {
	installed := install(t)
	_, err := upgrade.Run(context.Background(), releaseOpts(installed, fakeRelease(t, "9.9.9", sumOf([]byte("other")))))
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	untouched(t, installed)
}

func TestReleaseAlreadyCurrent(t *testing.T) {
	installed := install(t)
	var out bytes.Buffer
	o := releaseOpts(installed, fakeRelease(t, "9.9.9", ""))
	o.Current = "berimbau 9.9.9 (commit abc123)"
	o.Out = &out
	res, err := upgrade.Run(context.Background(), o)
	if err != nil || !res.Current {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if !strings.Contains(out.String(), "already on berimbau 9.9.9 (commit abc123)") {
		t.Errorf("output = %q", out.String())
	}
	untouched(t, installed)
}

func TestReleaseChecksumLineMissing(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"berimbau": "#!/bin/sh\n"})
	url, _ := serve(t, archive, sumOf(archive)+"  other.tar.gz\n", 0)
	if _, err := upgrade.Run(context.Background(), releaseOpts(installed, url)); err == nil {
		t.Fatal("no error for a missing checksums line")
	}
	untouched(t, installed)
}

func TestReleaseHTTPError(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"berimbau": "#!/bin/sh\n"})
	url, _ := serve(t, archive, sumOf(archive)+"  "+archiveName()+"\n", http.StatusNotFound)
	_, err := upgrade.Run(context.Background(), releaseOpts(installed, url))
	if err == nil || !strings.Contains(err.Error(), url+"/"+archiveName()) {
		t.Fatalf("err = %v, want it to name the URL", err)
	}
	untouched(t, installed)
}

func TestReleaseArchiveWithoutBinary(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"README": "hello"})
	url, _ := serve(t, archive, sumOf(archive)+"  "+archiveName()+"\n", 0)
	if _, err := upgrade.Run(context.Background(), releaseOpts(installed, url)); err == nil {
		t.Fatal("no error for an archive without berimbau")
	}
	untouched(t, installed)
}

func TestReleaseEmptyChecksums(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"berimbau": "#!/bin/sh\n"})
	url, _ := serve(t, archive, "", 0)
	if _, err := upgrade.Run(context.Background(), releaseOpts(installed, url)); err == nil {
		t.Fatal("no error for empty checksums.txt")
	}
	untouched(t, installed)
}

func TestReleaseBadVersionOutput(t *testing.T) {
	installed := install(t)
	url := fakeScriptRelease(t, "#!/bin/sh\necho garbage\n", "")
	if _, err := upgrade.Run(context.Background(), releaseOpts(installed, url)); err == nil {
		t.Fatal("no error for a build that prints garbage")
	}
	untouched(t, installed)
}

func TestCheckoutWinsOverRelease(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"berimbau": "#!/bin/sh\n"})
	url, hits := serve(t, archive, sumOf(archive)+"  "+archiveName()+"\n", 0)
	o := releaseOpts(installed, url)
	o.From = t.TempDir()
	_, err := upgrade.Run(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "not a berimbau checkout") {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 0 {
		t.Errorf("the server saw %d requests", hits.Load())
	}
	untouched(t, installed)
}

func TestRecordedCheckoutWinsOverRelease(t *testing.T) {
	installed := install(t)
	archive := tarGz(t, map[string]string{"berimbau": "#!/bin/sh\n"})
	url, hits := serve(t, archive, sumOf(archive)+"  "+archiveName()+"\n", 0)
	o := releaseOpts(installed, url)
	write(t, o.RecordPath, t.TempDir()+"\n")
	_, err := upgrade.Run(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "not a berimbau checkout") {
		t.Fatalf("err = %v", err)
	}
	if hits.Load() != 0 {
		t.Errorf("the server saw %d requests", hits.Load())
	}
	untouched(t, installed)
}

// noDownload is a release server that fails the test when anything is fetched.
func noDownload(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("fetched %s: the refusal must come before any download", r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestUpgradeRefusesAPackageManagedBinary(t *testing.T) {
	url := noDownload(t)
	for _, installed := range []string{"/usr/bin/berimbau", "/opt/homebrew/bin/berimbau", "/nix/store/x-berimbau/bin/berimbau"} {
		_, err := upgrade.Run(context.Background(), upgrade.Options{Installed: installed, RecordPath: filepath.Join(t.TempDir(), "rec"), ReleaseURL: url})
		if err == nil || !strings.Contains(err.Error(), "package manager") {
			t.Errorf("%s: err = %v, want a package manager refusal", installed, err)
		}
	}
}

func TestUpgradeRefusesADirectoryItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	dir := t.TempDir()
	installed := filepath.Join(dir, "berimbau")
	if err := os.WriteFile(installed, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	_, err := upgrade.Run(context.Background(), upgrade.Options{Installed: installed, RecordPath: filepath.Join(t.TempDir(), "rec"), ReleaseURL: noDownload(t)})
	if err == nil || !strings.Contains(err.Error(), "directory you own") {
		t.Fatalf("err = %v, want a refusal naming a directory you own", err)
	}
	if got, _ := os.ReadFile(installed); string(got) != "old" {
		t.Errorf("installed = %q, want it untouched", got)
	}
}

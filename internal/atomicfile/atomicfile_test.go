package atomicfile_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"berimbau/internal/atomicfile"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteCreatesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := atomicfile.Write(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != "x" || fi.Mode().Perm() != 0o644 {
		t.Errorf("got %q mode %v", b, fi.Mode().Perm())
	}
}

func TestWriteModeIsTheOneGiven(t *testing.T) {
	for _, m := range []os.FileMode{0o600, 0o644} {
		p := filepath.Join(t.TempDir(), "f")
		if err := atomicfile.Write(p, []byte("x"), m); err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != m {
			t.Errorf("mode %v, want %v", fi.Mode().Perm(), m)
		}
	}
}

func TestWriteReplacesExisting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	os.WriteFile(p, []byte("old"), 0o600)
	if err := atomicfile.Write(p, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Errorf("got %q", b)
	}
}

// failing makes a target the rename cannot replace: a non-empty directory.
func failing(t *testing.T) (dir, target string) {
	dir = t.TempDir()
	target = filepath.Join(dir, "f")
	if err := os.MkdirAll(filepath.Join(target, "keep"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, target
}

func TestWriteFailedRenameKeepsOldFile(t *testing.T) {
	_, target := failing(t)
	if err := atomicfile.Write(target, []byte("new"), 0o644); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
		t.Errorf("the old directory is not intact: %v", err)
	}
}

func TestWriteFailureLeavesNoTemp(t *testing.T) {
	dir, target := failing(t)
	if err := atomicfile.Write(target, []byte("new"), 0o644); err == nil {
		t.Fatal("want an error")
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "f" {
		t.Errorf("directory holds %v", got)
	}
}

func TestWriteMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "missing", "f")
	if err := atomicfile.Write(p, []byte("x"), 0o644); err == nil {
		t.Fatal("want an error")
	}
	if got := names(t, dir); len(got) != 0 {
		t.Errorf("created %v", got)
	}
}

func TestWriteEmptyData(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := atomicfile.Write(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Size() != 0 || fi.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", fi, err)
	}
}

func TestWriteConcurrentSamePath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	var wg sync.WaitGroup
	for _, s := range []string{"aaaa", "bbbbbbbb"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := atomicfile.Write(p, []byte(s), 0o644); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if b, _ := os.ReadFile(p); string(b) != "aaaa" && string(b) != "bbbbbbbb" {
		t.Errorf("got %q", b)
	}
	if got := names(t, dir); len(got) != 1 {
		t.Errorf("directory holds %v", got)
	}
}

func TestReplacePutsTmpOverPath(t *testing.T) {
	dir := t.TempDir()
	tmp, p := filepath.Join(dir, "tmp"), filepath.Join(dir, "f")
	for path, body := range map[string]string{tmp: "new", p: "old"} {
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := atomicfile.Replace(tmp, p); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" || len(names(t, dir)) != 1 {
		t.Fatalf("content %q, files %v", b, names(t, dir))
	}
	if err := atomicfile.Replace(tmp, p); err == nil {
		t.Fatal("a missing tmp gave no error")
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("a failed Replace changed the file to %q", b)
	}
}

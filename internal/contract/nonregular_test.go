package contract_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/contract"
)

// An agent writes its run directory: a file it replaced with a FIFO, a directory or a
// symlink must be refused at once, never block the read.
func TestRunDirReadsRefuseNonRegularFiles(t *testing.T) {
	reads := map[string]func(dir string) error{
		contract.MetaFile: func(d string) error { _, err := contract.ReadMeta(d); return err },
		contract.ExitFile: func(d string) error { _, err := contract.ReadExit(d); return err },
		contract.ProcFile: func(d string) error { _, err := contract.ReadProc(d); return err },
		contract.SpecFile: func(d string) error { _, err := contract.ReadSpec(d); return err },
	}
	makers := map[string]func(t *testing.T, path string){
		"fifo": func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"symlink": func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, read := range reads {
		for kind, mk := range makers {
			t.Run(name+"/"+kind, func(t *testing.T) {
				dir := t.TempDir()
				mk(t, filepath.Join(dir, name))
				done := make(chan error, 1)
				go func() { done <- read(dir) }()
				select {
				case err := <-done:
					if !errors.Is(err, contract.ErrNotRegular) {
						t.Fatalf("err = %v, want ErrNotRegular", err)
					}
					if !strings.Contains(err.Error(), name) {
						t.Fatalf("err = %q does not name %s", err, name)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("the read blocked")
				}
			})
		}
	}
}

func TestReadMetaRegularFileStillRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, contract.MetaFile), []byte(`{"resume_token":"t"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if m, err := contract.ReadMeta(dir); err != nil || m.ResumeToken != "t" {
		t.Fatalf("ReadMeta = %+v, %v", m, err)
	}
}

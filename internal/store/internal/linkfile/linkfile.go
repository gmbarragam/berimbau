// Package linkfile writes a file once: readers see all of it or nothing, and of
// several writers across goroutines and processes exactly one wins.
package linkfile

import (
	"os"
	"path/filepath"
)

// Create writes data to a fsynced temp file in tmpDir, then links it to dst. It
// returns an error wrapping fs.ErrExist when dst already exists. tmpDir and dst must
// be on one filesystem.
func Create(tmpDir, dst string, data []byte) error {
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(tmpDir, "w-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Link(f.Name(), dst)
}

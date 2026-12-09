// Package atomicfile replaces a file's content in one step: write a temp file next to
// it, then rename it over the target, so a reader sees the old or the new, never a mix.
package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
)

// Write puts data in path with permissions mode, through a temp file in path's
// directory. It does not create the directory. On any error the temp file is removed
// and the old file is untouched.
func Write(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

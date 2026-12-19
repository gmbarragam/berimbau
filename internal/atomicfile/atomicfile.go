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
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = Replace(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// Replace renames tmp, a finished file in path's directory, over path. It first puts
// tmp's content on the disk: a rename can reach the disk before the content does, and a
// machine that stops in between is left with a file of zero bytes under path's name.
func Replace(tmp, path string) error {
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

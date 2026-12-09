package cli_test

import (
	"os"
	"path/filepath"
)

// openLockFile opens (and makes) the file at path, for a test that holds a flock on it.
func openLockFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
}

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"berimbau/internal/atomicfile"
	"berimbau/internal/page"
)

// EnsureIdentity gives the config at path an identity when it has none: lookup returns
// the login, and the line identity = "github:<login>" goes first in the file (a
// top-level key, so before any table). A config that has an identity, a file that does
// not parse, and a lookup that fails or returns an unsafe login are left alone: Load
// reports what is missing.
func EnsureIdentity(path string, lookup func() (string, error)) error {
	old, err := os.ReadFile(path)
	mode := os.FileMode(0o644)
	switch {
	case errors.Is(err, os.ErrNotExist):
		old = nil
	case err != nil:
		return nil
	default:
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
	}
	// A key set to "" counts: a second identity line would make the file not parse.
	var have map[string]any
	if md, err := toml.Decode(string(old), &have); err != nil || md.IsDefined("identity") {
		return nil
	}
	login, err := lookup()
	if err != nil {
		return nil
	}
	id := "github:" + login
	if login == "" || page.SafeName(id) != nil {
		return nil
	}
	data := append([]byte(fmt.Sprintf("identity = %q\n", id)), old...)

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := atomicfile.Write(path, data, mode); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

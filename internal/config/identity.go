package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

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
	var have struct {
		Identity string `toml:"identity"`
	}
	if _, err := toml.Decode(string(old), &have); err != nil || have.Identity != "" {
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
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("config: %w", err)
	}
	return nil
}

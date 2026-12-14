package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"berimbau/internal/atomicfile"
	"berimbau/internal/page"
)

// EnsureIdentity gives the config at path an identity when it has none: lookup returns
// the login, and identity = "github:<login>" is written (WriteIdentity). A lookup that
// fails or returns an unsafe login writes nothing: Load reports what is missing.
func EnsureIdentity(path string, lookup func() (string, error)) error {
	_, err := WriteIdentity(path, func() string {
		login, err := lookup()
		id := "github:" + login
		if err != nil || login == "" || page.SafeName(id) != nil {
			return ""
		}
		return id
	})
	return err
}

// WriteIdentity puts the line identity = "<id>" first in the config at path (a
// top-level key, so before any table), keeping the file's mode and the rest of it; a
// missing file is created. id is asked only when the file has no identity. A file that
// has one, does not read or does not parse, and an id of "", are left alone. It reports
// whether it wrote. A symlink stays one: its target is written.
func WriteIdentity(path string, id func() string) (bool, error) {
	// The write renames over the path, which would replace the link with a file.
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	old, err := os.ReadFile(path)
	mode := os.FileMode(0o644)
	switch {
	case errors.Is(err, os.ErrNotExist):
		old = nil
	case err != nil:
		return false, nil
	default:
		if fi, err := os.Stat(path); err == nil {
			mode = fi.Mode().Perm()
		}
	}
	// A key set to "" counts: a second identity line would make the file not parse.
	var have map[string]any
	if md, err := toml.Decode(string(old), &have); err != nil || md.IsDefined("identity") {
		return false, nil
	}
	who := id()
	if who == "" {
		return false, nil
	}
	data := append([]byte(fmt.Sprintf("identity = %q\n", who)), old...)

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("config: %w", err)
	}
	if err := atomicfile.Write(path, data, mode); err != nil {
		return false, fmt.Errorf("config: %w", err)
	}
	return true, nil
}

// LocalIdentity is the identity of the OS user named user, for a person gh does not
// know: "local:<user>", the name lowercased, without a DOMAIN\ prefix, what an
// identity cannot hold turned into "-" and cut to the length of one. "" when nothing
// usable is left.
func LocalIdentity(user string) string {
	user = user[strings.LastIndexByte(user, '\\')+1:]
	user = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(user))
	if strings.Trim(user, "-._") == "" {
		return ""
	}
	const prefix, longest = "local:", 64 // the longest name page.SafeName takes
	id := prefix + user[:min(len(user), longest-len(prefix))]
	if page.SafeName(id) != nil {
		return ""
	}
	return id
}

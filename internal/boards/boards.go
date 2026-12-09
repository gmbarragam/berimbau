// Package boards is the registry of the boards on this machine: boards.toml, next to
// config.toml. It is the one owner of that file.
package boards

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"berimbau/internal/config"
)

// Board is one registered project.
type Board struct {
	Path   string // absolute, clean project root
	MaxWIP int    // 0 = none; caps this board's units within the machine's wip
	Config string // absolute, clean path of a config.toml; "" = the machine config
}

// Registry is the content of one boards.toml, in file order.
type Registry struct {
	Path   string
	Boards []Board
}

type file struct {
	Board []struct {
		Path   string `toml:"path"`
		MaxWIP *int   `toml:"max_wip"`
		Config string `toml:"config"`
	} `toml:"board"`
}

// DefaultPath is boards.toml in the directory of the config path.
func DefaultPath() (string, error) {
	p, err := config.DefaultPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "boards.toml"), nil
}

// Load reads path; a missing file is an empty registry.
func Load(path string) (*Registry, error) {
	var f file
	md, err := toml.DecodeFile(path, &f)
	if errors.Is(err, os.ErrNotExist) {
		return &Registry{Path: path}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("boards: %w", err)
	}
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	for _, k := range md.Undecoded() {
		add("unknown key %q", k.String())
	}
	r := &Registry{Path: path}
	seen := map[string]bool{}
	for i, b := range f.Board {
		switch {
		case b.Path == "":
			add("board %d: path is not set", i+1)
		case !filepath.IsAbs(b.Path) || filepath.Clean(b.Path) != b.Path:
			add("board %d: path %q must be absolute and clean", i+1, b.Path)
		case seen[b.Path]:
			add("board %d: path %q is listed twice", i+1, b.Path)
		}
		seen[b.Path] = true
		if b.Config != "" && (!filepath.IsAbs(b.Config) || filepath.Clean(b.Config) != b.Config) {
			add("board %q: config %q must be absolute and clean", b.Path, b.Config)
		}
		e := Board{Path: b.Path, Config: b.Config}
		if b.MaxWIP != nil {
			if *b.MaxWIP < 1 {
				add("board %q: max_wip %d must be at least 1", b.Path, *b.MaxWIP)
			}
			e.MaxWIP = *b.MaxWIP
		}
		r.Boards = append(r.Boards, e)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("boards: %s:\n%w", path, errors.Join(errs...))
	}
	return r, nil
}

// clean makes root absolute and clean, without resolving symlinks.
func clean(root string) (string, error) {
	return filepath.Abs(root)
}

// Add registers root, keeping an existing entry (and its config and max_wip). It reports whether
// the entry is new.
func (r *Registry) Add(root string) (added bool, err error) {
	p, err := clean(root)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(r.Boards, func(b Board) bool { return b.Path == p }) {
		return false, nil
	}
	r.Boards = append(r.Boards, Board{Path: p})
	return true, nil
}

// Remove drops root; it reports whether there was an entry.
func (r *Registry) Remove(root string) (removed bool) {
	p, err := clean(root)
	if err != nil {
		return false
	}
	n := len(r.Boards)
	r.Boards = slices.DeleteFunc(r.Boards, func(b Board) bool { return b.Path == p })
	return len(r.Boards) < n
}

const header = "# The boards on this machine, one table per project root (berimbau help config).\n" +
	"# berimbau init adds the project it writes. config = \"<file>\" gives a board its own config.toml.\n"

// Save writes the registry atomically: a temp file in the same directory, then a rename.
func (r *Registry) Save() error {
	var b strings.Builder
	b.WriteString(header)
	for _, e := range r.Boards {
		fmt.Fprintf(&b, "\n[[board]]\npath = %s\n", quote(e.Path))
		if e.Config != "" {
			fmt.Fprintf(&b, "config = %s\n", quote(e.Config))
		}
		if e.MaxWIP > 0 {
			fmt.Fprintf(&b, "max_wip = %d\n", e.MaxWIP)
		}
	}
	dir := filepath.Dir(r.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("boards: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".boards-*.tmp")
	if err != nil {
		return fmt.Errorf("boards: %w", err)
	}
	_, err = tmp.WriteString(b.String())
	err = errors.Join(err, tmp.Chmod(0o644), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), r.Path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("boards: %w", err)
	}
	return nil
}

// quote is s as a TOML literal-safe basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Add registers root in the file at path, saving only when it is new.
func Add(path, root string) error {
	_, err := AddReport(path, root)
	return err
}

// AddReport is Add that says whether the entry is new.
func AddReport(path, root string) (added bool, err error) {
	r, err := Load(path)
	if err != nil {
		return false, err
	}
	if added, err = r.Add(root); err != nil || !added {
		return false, err
	}
	return true, r.Save()
}

// Remove drops root from the file at path, saving only when it was there.
func Remove(path, root string) error {
	r, err := Load(path)
	if err != nil {
		return err
	}
	if !r.Remove(root) {
		return nil
	}
	return r.Save()
}

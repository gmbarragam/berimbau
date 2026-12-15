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

	"berimbau/internal/atomicfile"
	"berimbau/internal/config"
)

// Board is one registered project.
type Board struct {
	Path   string // absolute, clean project root; Real after LoadReal
	MaxWIP int    // 0 = none; caps this board's units within the machine's wip
	Config string // absolute, clean path of a config.toml; "" = the machine config
	Paused bool   // no new run starts in this board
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
		Paused bool   `toml:"paused"`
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
		e := Board{Path: b.Path, Config: b.Config, Paused: b.Paused}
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

// Real is p absolute with symlinks resolved (just absolute if it does not resolve): the only normaliser.
func Real(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p
}

// LoadReal is Load with paths made Real and a repeated one dropped: the first entry wins.
func LoadReal(path string) (*Registry, error) {
	r, err := Load(path)
	if err != nil {
		return nil, err
	}
	var real []Board
	for _, b := range r.Boards {
		if b.Path = Real(b.Path); !slices.ContainsFunc(real, func(o Board) bool { return o.Path == b.Path }) {
			real = append(real, b)
		}
	}
	return &Registry{Path: r.Path, Boards: real}, nil
}

// LoadDefault is LoadReal of DefaultPath.
func LoadDefault() (*Registry, error) {
	file, err := DefaultPath()
	if err != nil {
		return nil, err
	}
	return LoadReal(file)
}

// Find is the board registered for the project at root, compared by real path.
func (r *Registry) Find(root string) (b Board, ok bool) {
	real := Real(root)
	if i := slices.IndexFunc(r.Boards, func(b Board) bool { return Real(b.Path) == real }); i >= 0 {
		return r.Boards[i], true
	}
	return
}

// Name is what a person calls b: its directory's base name, or its full path when another
// project of the registry has the same base name.
func (r *Registry) Name(b Board) string {
	base, real := filepath.Base(b.Path), Real(b.Path)
	for _, o := range r.Boards {
		if filepath.Base(o.Path) == base && Real(o.Path) != real {
			return b.Path
		}
	}
	return base
}

// Lookup is the board arg names. ".", ".." and an arg with a path separator are paths;
// anything else is a base name first, then a path.
func (r *Registry) Lookup(arg string) (Board, error) {
	isPath := arg == "." || arg == ".." || strings.ContainsRune(arg, filepath.Separator)
	if arg != "" && !isPath {
		var named []Board
		for _, b := range r.Boards {
			if filepath.Base(b.Path) == arg && !slices.ContainsFunc(named, func(o Board) bool { return Real(o.Path) == Real(b.Path) }) {
				named = append(named, b)
			}
		}
		switch {
		case len(named) == 1:
			return named[0], nil
		case len(named) > 1:
			var paths []string
			for _, b := range named {
				paths = append(paths, b.Path)
			}
			return Board{}, fmt.Errorf("%d boards are named %q, give one by its path:\n  %s", len(named), arg, strings.Join(paths, "\n  "))
		}
	}
	if arg != "" { // Real("") is the working directory
		if b, ok := r.Find(arg); ok {
			return b, nil
		}
	}
	return Board{}, fmt.Errorf("%w %q: run `berimbau boards` for the list", ErrNoBoard, arg)
}

// ErrNoBoard is what Lookup wraps when no registered board matches.
var ErrNoBoard = errors.New("no board")

// SetPaused sets every entry of the project at root, so that symlink duplicates agree,
// and reports whether one of them changed.
func (r *Registry) SetPaused(root string, paused bool) (changed bool) {
	real := Real(root)
	for i, b := range r.Boards {
		if Real(b.Path) == real && b.Paused != paused {
			r.Boards[i].Paused, changed = paused, true
		}
	}
	return changed
}

// Remove drops every entry of the project at root (symlink duplicates go together), keeps
// the order of the others, and reports whether any went.
func (r *Registry) Remove(root string) (removed bool) {
	real := Real(root)
	kept := r.Boards[:0:0]
	for _, b := range r.Boards {
		if Real(b.Path) == real {
			removed = true
			continue
		}
		kept = append(kept, b)
	}
	if removed {
		r.Boards = kept
	}
	return removed
}

// Add registers root, keeping an existing entry (and its config, max_wip and paused). It
// reports whether the entry is new.
func (r *Registry) Add(root string) (added bool, err error) {
	if _, ok := r.Find(root); ok {
		return false, nil
	}
	r.Boards = append(r.Boards, Board{Path: Real(root)})
	return true, nil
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
		if e.Paused {
			b.WriteString("paused = true\n")
		}
	}
	dir := filepath.Dir(r.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("boards: %w", err)
	}
	if err := atomicfile.Write(r.Path, []byte(b.String()), 0o644); err != nil {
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

// AddReport registers root in the file at path, saving only when it is new, and says
// whether the entry is new.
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

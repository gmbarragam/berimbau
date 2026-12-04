// Package config reads the machine's config.toml: who is acting, on which machine, and
// where the board's events are stored.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"berimbau/internal/event"
	"berimbau/internal/page"
)

type Config struct {
	Identity   string // github:login; the actor id of every command
	Machine    string
	Consent    string        // card | step: how long a take holds (design §13.4)
	KillGrace  time.Duration // TERM → KILL
	InlineWait time.Duration // per tick, total wait for checks before yielding
	Store      Store
	Env        map[string][]string // "agent:<name>" | "check:<name>" → variables passed through
	Notifiers  []Notifier
}

// Notifier is a program that gets the events about this person, one JSON object on
// stdin each (design §13.7).
type Notifier struct {
	Name    string       // names the log file, runs/notify/<name>.log
	Argv    []string     // Argv[0] resolved to an absolute path at load
	Kinds   []event.Kind // empty: every kind
	About   string       // me | all
	Self    bool         // deliver the events this person wrote
	Timeout time.Duration
	Env     []string // variables passed through, besides PATH and HOME
}

// Wants reports whether n takes events of kind k.
func (n Notifier) Wants(k event.Kind) bool { return len(n.Kinds) == 0 || slices.Contains(n.Kinds, k) }

type Store struct {
	Kind string // file
	Root string // absolute
}

type file struct {
	Identity   string `toml:"identity"`
	Machine    string `toml:"machine"`
	Consent    string `toml:"consent"`
	KillGrace  string `toml:"kill_grace"`
	InlineWait string `toml:"inline_wait"`
	Store      struct {
		Kind string `toml:"kind"`
		Root string `toml:"root"`
	} `toml:"store"`
	Env      map[string][]string `toml:"env"`
	Notifier []struct {
		Name    string   `toml:"name"`
		Argv    []string `toml:"argv"`
		Kinds   []string `toml:"kinds"`
		About   string   `toml:"about"`
		Self    bool     `toml:"self"`
		Timeout string   `toml:"timeout"`
		Env     []string `toml:"env"`
	} `toml:"notifier"`
}

// DefaultPath is $BERIMBAU_CONFIG, else $XDG_CONFIG_HOME/berimbau/config.toml, else
// ~/.config/berimbau/config.toml.
func DefaultPath() (string, error) {
	if p := os.Getenv("BERIMBAU_CONFIG"); p != "" {
		return p, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "berimbau", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	return filepath.Join(home, ".config", "berimbau", "config.toml"), nil
}

// Load reads path; a missing file is an empty one. A relative store root is relative
// to project.
func Load(path, project string) (*Config, error) {
	var f file
	md, err := toml.DecodeFile(path, &f)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("config: %w", err)
	}
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	for _, k := range md.Undecoded() {
		add("unknown key %q", k.String())
	}

	c := &Config{Identity: f.Identity, Machine: f.Machine, Consent: f.Consent, Env: f.Env,
		Store: Store{Kind: f.Store.Kind, Root: f.Store.Root}}
	switch err := page.SafeName(c.Identity); {
	case c.Identity == "":
		add(`identity is not set: add identity = "github:<login>"`)
	case err != nil:
		add("identity: %v", err)
	}
	if c.Machine == "" {
		host, err := os.Hostname()
		if err != nil {
			add("machine is not set and the hostname is unreadable: %v", err)
		}
		c.Machine = MachineFromHostname(host)
	}
	if err := page.SafeName(c.Machine); err != nil {
		add("machine: %v", err)
	}
	switch c.Consent {
	case "":
		c.Consent = "card"
	case "card", "step":
	default:
		add("consent %q must be card or step", c.Consent)
	}
	for _, d := range []struct {
		name, raw string
		def       time.Duration
		out       *time.Duration
	}{{"kill_grace", f.KillGrace, 10 * time.Second, &c.KillGrace}, {"inline_wait", f.InlineWait, 20 * time.Second, &c.InlineWait}} {
		*d.out = d.def
		if d.raw == "" {
			continue
		}
		v, err := time.ParseDuration(d.raw)
		if err != nil || v < 0 {
			add("%s %q is not a duration such as \"10s\"", d.name, d.raw)
		}
		*d.out = v
	}
	switch c.Store.Kind {
	case "", "file":
		c.Store.Kind = "file"
	case "ai-memory":
		add(`store kind "ai-memory" is not built yet: use kind = "file"`)
	default:
		add("store kind %q must be file", c.Store.Kind)
	}
	if c.Store.Root == "" {
		c.Store.Root = filepath.Join(".berimbau", "store")
	}
	if !filepath.IsAbs(c.Store.Root) {
		c.Store.Root = filepath.Join(project, c.Store.Root)
	}
	for k := range c.Env {
		if !strings.HasPrefix(k, "agent:") && !strings.HasPrefix(k, "check:") {
			add("env key %q must be agent:<name> or check:<name>", k)
		}
	}
	names := map[string]bool{}
	for i, raw := range f.Notifier {
		n := Notifier{Name: raw.Name, Argv: raw.Argv, About: cmp.Or(raw.About, "me"), Self: raw.Self, Timeout: 5 * time.Second, Env: raw.Env}
		at := fmt.Sprintf("notifier %q", raw.Name)
		switch err := page.SafeName(n.Name); {
		case n.Name == "":
			at = fmt.Sprintf("notifier %d", i+1)
			add("%s: name is not set", at)
		case err != nil:
			add("%s: %v", at, err)
		case names[n.Name]:
			add("%s: the name is used twice", at)
		}
		names[n.Name] = true
		if len(n.Argv) == 0 {
			add("%s: argv is empty", at)
		} else if exe, err := resolve(n.Argv[0]); err != nil {
			add("%s: %v", at, err)
		} else {
			n.Argv = append([]string{exe}, n.Argv[1:]...)
		}
		for _, k := range raw.Kinds {
			if !slices.Contains(event.Kinds(), event.Kind(k)) {
				add("%s: %q is not an event kind", at, k)
			}
			n.Kinds = append(n.Kinds, event.Kind(k))
		}
		if n.About != "me" && n.About != "all" {
			add("%s: about %q must be me or all", at, n.About)
		}
		if raw.Timeout != "" {
			v, err := time.ParseDuration(raw.Timeout)
			if err != nil || v <= 0 {
				add("%s: timeout %q is not a positive duration such as \"5s\"", at, raw.Timeout)
			}
			n.Timeout = v
		}
		for _, name := range n.Env {
			if name == "" || strings.ContainsAny(name, "=\x00") {
				add("%s: env %q is not a variable name", at, name)
			}
		}
		c.Notifiers = append(c.Notifiers, n)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("config: %s:\n%w", path, errors.Join(errs...))
	}
	return c, nil
}

// resolve finds a notifier's program: an absolute path, or a name on PATH.
func resolve(name string) (string, error) {
	if strings.Contains(name, "/") && !filepath.IsAbs(name) {
		return "", fmt.Errorf("argv[0] %q must be an absolute path or a name found in PATH", name)
	}
	exe, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("argv[0]: %w", err)
	}
	return filepath.Abs(exe)
}

// MachineFromHostname lowercases host, turns every character outside [a-z0-9_.:-] into
// "-" and keeps at most 64 characters. The result may still fail page.SafeName.
func MachineFromHostname(host string) string {
	m := []rune(strings.ToLower(host))
	for i, r := range m {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:-", r)) {
			m[i] = '-'
		}
	}
	return string(m[:min(len(m), 64)])
}

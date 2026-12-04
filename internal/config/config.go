// Package config reads the machine's config.toml: who is acting, on which machine, and
// where the board's events are stored.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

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
}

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
	Env map[string][]string `toml:"env"`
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
	if len(errs) > 0 {
		return nil, fmt.Errorf("config: %s:\n%w", path, errors.Join(errs...))
	}
	return c, nil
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

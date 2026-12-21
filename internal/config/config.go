// Package config reads the machine's config.toml: who is acting, on which machine, and
// where the board's events are stored.
package config

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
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
	Path      string // absolute path of the file Load read; agents and checks get it as BERIMBAU_CONFIG
	Identity  string // github:login; the actor id of every command
	Machine   string
	Consent   string        // card | step: how long a take holds (state.Card.ConsentFor)
	KillGrace time.Duration // TERM → KILL
	// RunTasksMax and RunCPUPercent limit each run's cgroup scope; 0 is no limit.
	RunTasksMax   int
	RunCPUPercent int
	InlineWait    time.Duration // per tick, total wait for checks before yielding
	WIP           int           // capacity of a checkout in step weight units; more than 1 needs a workspace hook
	// ReserveAfter is how long a card waits for room before it holds newer cards back
	// (engine.Env.Reserved): nil never (pure backfill), 0 at once (strict FIFO).
	// Load defaults it to 10 minutes.
	ReserveAfter *time.Duration
	// AutoTake lets tick take the free cards that fit (engine.AutoTake). Absent is false.
	AutoTake bool
	// UpdateCheck lets status, inbox and card say a newer release is out. Absent is
	// true.
	UpdateCheck bool
	Store       Store
	Env         map[string][]string // "agent:<name>" | "check:<name>" → variables passed through
	Notifiers   []Notifier
}

// Notifier is a program that gets the events about this person, one JSON object on
// stdin each (engine.Notify).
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

// Store is where the board's events live: files in a directory (kind file), one SQLite
// file in it (kind sqlite) or a project on an ai-memory server (kind ai-memory).
type Store struct {
	Kind               string // file | sqlite | ai-memory
	Root               string // file, sqlite: absolute
	URL                string // ai-memory: the server, with no trailing slash
	Workspace, Project string // ai-memory: the board's scope; default berimbau and the project's directory name (empty when loaded with no project)
	KeyFile            string // ai-memory: absolute path of the file that holds the person's aim_ key
}

// ID is the key of the local cache (store.Cached): 16 hex characters that differ when s
// names another set of pages. That is the kind and the cleaned root, or the ai-memory
// url, workspace and project. KeyFile is left out, so rotating a key keeps the cache.
func (s Store) ID() string {
	of := []string{s.Kind, filepath.Clean(s.Root)}
	if s.Kind == "ai-memory" {
		of = []string{s.Kind, s.URL, s.Workspace, s.Project}
	}
	sum := sha256.Sum256([]byte(strings.Join(of, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// File is the shape of config.toml.
type File struct {
	Identity      string `toml:"identity"`
	Machine       string `toml:"machine"`
	Consent       string `toml:"consent"`
	KillGrace     string `toml:"kill_grace"`
	InlineWait    string `toml:"inline_wait"`
	RunTasksMax   *int   `toml:"run_tasks_max"`
	RunCPUPercent *int   `toml:"run_cpu_percent"`
	WIP           *int   `toml:"wip"`
	ReserveAfter  string `toml:"reserve_after"`
	AutoTake      bool   `toml:"auto_take"`
	UpdateCheck   *bool  `toml:"update_check"`
	Store         struct {
		Kind      string `toml:"kind"`
		Root      string `toml:"root"`
		URL       string `toml:"url"`
		Workspace string `toml:"workspace"`
		Project   string `toml:"project"`
		KeyFile   string `toml:"key_file"`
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
	return UserPath()
}

// UserPath is DefaultPath with BERIMBAU_CONFIG unset.
func UserPath() (string, error) {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "berimbau", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	return filepath.Join(home, ".config", "berimbau", "config.toml"), nil
}

func (f File) updateCheck() bool { return f.UpdateCheck == nil || *f.UpdateCheck }

// UpdateCheck reads update_check from the config.toml at path and checks nothing
// else, so a missing identity does not turn the check off. A missing file means on.
func UpdateCheck(path string) (bool, error) {
	var f File
	if _, err := toml.DecodeFile(path, &f); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("config: %w", err)
	}
	return f.updateCheck(), nil
}

// defaultStoreProject is set when set, else the project's directory name made a safe
// id; with no project there is nothing to derive it from and it stays empty.
func defaultStoreProject(set, project string) string {
	if set != "" || project == "" {
		return set
	}
	return MachineFromHostname(filepath.Base(project))
}

// Load reads path; a missing file is an empty one. A relative store root is relative
// to project, a relative key_file to the directory of path. With an empty project (the
// machine config read with no board) the store keys that derive from the project are
// neither defaulted nor checked: a relative file root stays relative and an ai-memory
// project stays empty unless [store] sets it, and then it is checked.
func Load(path, project string) (*Config, error) {
	var f File
	md, err := toml.DecodeFile(path, &f)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("config: %w", err)
	}
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	for _, k := range md.Undecoded() {
		add("unknown key %q", k.String())
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c := &Config{Path: abs, Identity: f.Identity, Machine: f.Machine, Consent: f.Consent, Env: f.Env, AutoTake: f.AutoTake,
		UpdateCheck: f.updateCheck(),
		Store: Store{Kind: f.Store.Kind, Root: f.Store.Root, URL: f.Store.URL, Workspace: f.Store.Workspace,
			Project: f.Store.Project, KeyFile: f.Store.KeyFile}}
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
	c.RunTasksMax = 4096
	for _, n := range []struct {
		key string
		v   *int
		out *int
	}{{"run_tasks_max", f.RunTasksMax, &c.RunTasksMax}, {"run_cpu_percent", f.RunCPUPercent, &c.RunCPUPercent}} {
		if n.v == nil {
			continue
		}
		if *n.v < 0 {
			add("%s %d must be 0 (no limit) or more", n.key, *n.v)
		}
		*n.out = *n.v
	}
	c.WIP = 1
	if f.WIP != nil {
		if *f.WIP < 1 {
			add("wip %d must be at least 1", *f.WIP)
		}
		c.WIP = *f.WIP
	}
	if f.ReserveAfter != "off" {
		after := 10 * time.Minute
		if f.ReserveAfter != "" {
			v, err := time.ParseDuration(f.ReserveAfter)
			if err != nil || v < 0 {
				add(`reserve_after %q is not a duration such as "10m", "0" or "off"`, f.ReserveAfter)
			}
			after = v
		}
		c.ReserveAfter = &after
	}
	switch s := &c.Store; s.Kind {
	case "", "file", "sqlite":
		s.Kind = cmp.Or(s.Kind, "file")
		if s.URL != "" || s.Workspace != "" || s.Project != "" || s.KeyFile != "" {
			add(`store: url, workspace, project and key_file are for kind = "ai-memory"`)
		}
		s.Root = cmp.Or(s.Root, filepath.Join(".berimbau", "store"))
		if project != "" && !filepath.IsAbs(s.Root) {
			s.Root = filepath.Join(project, s.Root)
		}
	case "ai-memory":
		if s.Root != "" {
			add(`store: root is for kind = "file" or "sqlite"`)
		}
		s.URL = strings.TrimSuffix(s.URL, "/")
		switch u, err := url.Parse(s.URL); {
		case s.URL == "":
			add(`store: url is not set: add the ai-memory server, such as url = "http://127.0.0.1:49374"`)
		case err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "":
			add("store: url %q must be http://host:port or https://host, with an optional base path", s.URL)
		}
		s.Workspace = cmp.Or(s.Workspace, "berimbau")
		s.Project = defaultStoreProject(s.Project, project)
		for _, n := range []struct{ key, v string }{{"workspace", s.Workspace}, {"project", s.Project}} {
			if n.key == "project" && n.v == "" {
				continue // no board: the project is chosen per board
			}
			if !event.SafeID(n.v) {
				add("store: %s %q must match ^[a-z0-9][a-z0-9_.:-]{0,63}$; set it in [store]", n.key, n.v)
			}
		}
		switch {
		case s.KeyFile == "":
			add("store: key_file is not set: name the file that holds your aim_ key")
		case !filepath.IsAbs(s.KeyFile):
			s.KeyFile = filepath.Join(filepath.Dir(path), s.KeyFile)
		}
	default:
		add("store kind %q must be file, sqlite or ai-memory", c.Store.Kind)
	}
	for k, names := range c.Env {
		if !strings.HasPrefix(k, "agent:") && !strings.HasPrefix(k, "check:") {
			add("env key %q must be agent:<name> or check:<name>", k)
		}
		for _, name := range names {
			switch {
			case name == "" || strings.ContainsAny(name, "=\x00"):
				add("env %q: %q is not a variable name", k, name)
			case name == "PATH" || name == "HOME" || strings.HasPrefix(name, "BERIMBAU_"):
				add("env %q: %s is set by the engine; remove it from the list", k, name)
			}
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
			if !slices.Contains(event.Kinds(), event.Kind(k)) && event.Kind(k) != event.FlowBehind {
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
// "-" and keeps at most 64 characters. The result may still fail page.SafeName. It
// also makes the default ai-memory project from the project's directory name.
func MachineFromHostname(host string) string {
	m := []rune(strings.ToLower(host))
	for i, r := range m {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:-", r)) {
			m[i] = '-'
		}
	}
	return string(m[:min(len(m), 64)])
}

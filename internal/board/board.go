// Package board reads .berimbau/board.toml: the steps, their agents and checks, and
// their limits. Every name it accepts reaches event envelopes unchanged.
package board

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"berimbau/internal/page"
)

type Board struct {
	Root      string `toml:"-"` // the project: the directory holding .berimbau/
	MinEngine string `toml:"min_engine"`
	Runner    string `toml:"runner"`    // runs agents/<n>.md and checks/<n>.md: .berimbau/runners/<Runner>
	Workspace string `toml:"workspace"` // the workspace hook, relative to Root; "" runs every job in Root
	Defaults  Limits `toml:"defaults"`
	Steps     []Step `toml:"step"` // Steps[0] is where `add` puts a card
	Repos     Repos  `toml:"-"`    // [repos], empty without the table
	// RawRepos is [repos] as decoded: it mixes a string and tables. decodeRepos empties it.
	RawRepos map[string]toml.Primitive `toml:"repos"`
}

// Repos are the repositories a board's cards work in.
type Repos struct {
	Default string // the repository of a card that names none
	ByName  map[string]Repo
}

// Repo is one entry of [repos]. The one without Remote is the hub, the project itself.
type Repo struct {
	Remote string `toml:"remote"`
	Test   string `toml:"test"`
}

var repoName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Unloaded is the placeholder for a board.toml that did not load: only Root is set, with
// no steps, no repositories and no workspace. It is never ticked; the engine refuses every
// write that needs the board's contents, and reads that only look at cards go on.
func Unloaded(root string) *Board { return &Board{Root: root} }

// ValidRepoName reports whether name can be an entry of [repos].
func ValidRepoName(name string) bool {
	return name != "default" && repoName.MatchString(name) && page.SafeName(name) == nil
}

// Repo resolves a card's repository: name, else the default. ok is false when the
// board has no such entry; without [repos] only "" is ok, and names nothing.
func (b *Board) Repo(name string) (resolved string, r Repo, ok bool) {
	if len(b.Repos.ByName) == 0 {
		return name, Repo{}, name == ""
	}
	if name == "" {
		name = b.Repos.Default
	}
	r, ok = b.Repos.ByName[name]
	return name, r, ok
}

// decodeRepos fills Repos from RawRepos, and reports the values of a wrong type.
func (b *Board) decodeRepos(md toml.MetaData) []error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(b.RawRepos)) {
		if name == "default" {
			if err := md.PrimitiveDecode(b.RawRepos[name], &b.Repos.Default); err != nil {
				errs = append(errs, fmt.Errorf("[repos] default: %w", err))
			}
			continue
		}
		var r Repo
		if err := md.PrimitiveDecode(b.RawRepos[name], &r); err != nil {
			errs = append(errs, fmt.Errorf("[repos] %q: %w", name, err))
		}
		if b.Repos.ByName == nil {
			b.Repos.ByName = map[string]Repo{}
		}
		b.Repos.ByName[name] = r
	}
	return errs
}

func (b *Board) validateRepos() []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf("[repos] "+format, args...)) }
	switch {
	case b.Repos.Default == "":
		add("needs default = \"<name>\", naming one of its entries")
	case !hasKey(b.Repos.ByName, b.Repos.Default):
		add("default %q is not an entry", b.Repos.Default)
	}
	if b.Workspace == "" {
		add("needs workspace = \"<hook>\" in board.toml")
	}
	var hubs []string
	for _, name := range slices.Sorted(maps.Keys(b.Repos.ByName)) {
		r := b.Repos.ByName[name]
		if !ValidRepoName(name) {
			add("%q: name must match %s, in at most 64 characters", name, repoName)
		}
		if r.Remote == "" {
			hubs = append(hubs, name)
		} else if r.Test == "" {
			add("%q: an entry with a remote needs test", name)
		}
		if strings.HasPrefix(r.Remote, "-") {
			add("%q: remote must not start with -", name)
		}
		if strings.ContainsAny(r.Remote, "\r\n") {
			add("%q: remote must be one line", name)
		}
		if strings.ContainsAny(r.Test, "\r\n") {
			add("%q: test must be one line", name)
		}
	}
	if len(hubs) > 1 {
		add("%s: only one entry, the hub, may have no remote", strings.Join(hubs, ", "))
	}
	return errs
}

func hasKey(m map[string]Repo, k string) bool {
	_, ok := m[k]
	return ok
}

type Step struct {
	ID       string       `toml:"id"`
	Agents   []AgentEntry `toml:"agents"`
	Enter    []CheckRef   `toml:"enter"`
	Exit     []CheckRef   `toml:"exit"`
	Gate     string       `toml:"gate"` // none | human
	Owner    string       `toml:"owner"`
	Role     string       `toml:"role"` // "" | plan | execution | validation; recorded on the events that enter the step
	Next     string       `toml:"next"` // "" ⇒ passing this step makes the card done
	Requires []string     `toml:"requires"`
	Limits
}

// Limits are the overridable limits; nil means "not set here".
type Limits struct {
	MaxAttempts  *int      `toml:"max_attempts"`
	MaxResumes   *int      `toml:"max_resumes"`
	Timeout      *Duration `toml:"timeout"`
	CheckTimeout *Duration `toml:"check_timeout"`
	OnExhausted  *string   `toml:"on_exhausted"` // awaiting_human | failed
	Weight       *int      `toml:"weight"`       // units of a checkout's wip a card of the step occupies, 0 none
}

type AgentEntry struct {
	Name         string         `toml:"name"`
	When         []CheckRef     `toml:"when"`
	Params       map[string]any `toml:"params"`
	IsolatedHome bool           `toml:"isolated_home"`
}

type CheckRef struct {
	Check  string         `toml:"check"`
	Params map[string]any `toml:"params"`
}

// Duration is a duration written as a string ("30m"), never a bare number.
type Duration time.Duration

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Resolved are a step's limits after step > defaults > engine defaults.
type Resolved struct {
	MaxAttempts, MaxResumes int
	Timeout, CheckTimeout   time.Duration
	OnExhausted             string
	Weight                  int // units of wip, 0 or more
}

// Units is how much of a checkout's wip a card of the step occupies. A card of 0 units
// takes no part of it.
func (r Resolved) Units() int { return r.Weight }

var engineDefaults = Resolved{
	MaxAttempts: 3, MaxResumes: 2, Timeout: 30 * time.Minute, CheckTimeout: 15 * time.Minute,
	OnExhausted: "awaiting_human", Weight: 1,
}

var (
	stepID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	// ownerRE is a step owner; it reaches the envelope of each event that opens a visit.
	ownerRE = regexp.MustCompile(`^github:[a-z0-9-]{1,39}$`)
	// versionRE is a version EngineBelow orders: a release, or a build after one.
	versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:-([1-9][0-9]{0,8})-g[0-9a-f]{4,40})?$`)
)

const minEngineWants = "min_engine %q must be MAJOR.MINOR.PATCH, or a build's MAJOR.MINOR.PATCH-N-gCOMMIT"

// Load reads and validates <root>/.berimbau/board.toml. Unknown keys are errors, and
// every problem found is reported, one per line.
func Load(root string) (*Board, error) {
	path := filepath.Join(root, ".berimbau", "board.toml")
	b := &Board{Root: root}
	md, err := toml.DecodeFile(path, b)
	if err != nil {
		return nil, fmt.Errorf("board: %w", err)
	}
	errs := b.decodeRepos(md)
	for _, k := range md.Undecoded() {
		errs = append(errs, fmt.Errorf("unknown key %q", k.String()))
	}
	errs = append(errs, b.validate()...)
	if md.IsDefined("repos") {
		errs = append(errs, b.validateRepos()...)
	}
	b.RawRepos = nil
	if len(errs) > 0 {
		return nil, fmt.Errorf("board: %s:\n%w", path, errors.Join(errs...))
	}
	for i := range b.Steps {
		if b.Steps[i].Gate == "" {
			b.Steps[i].Gate = "none"
		}
	}
	return b, nil
}

func (b *Board) validate() []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	wrap := func(where string, err error) {
		if err != nil {
			add("%s: %v", where, err)
		}
	}
	if len(b.Steps) == 0 {
		add("no [[step]]: a board needs at least one")
	}
	if b.MinEngine != "" && !versionRE.MatchString(b.MinEngine) {
		add(minEngineWants, b.MinEngine)
	}
	wrap("[defaults]", b.Defaults.validate())
	if b.Runner != "" {
		_, err := b.executable("runners", "runner", b.Runner)
		wrap("runner", err)
	}
	if b.Workspace != "" {
		wrap("workspace", b.workspaceErr())
	}
	seen := map[string]bool{}
	for _, s := range b.Steps {
		switch {
		case !stepID.MatchString(s.ID):
			add("step %q: id must match %s", s.ID, stepID)
			continue
		case seen[s.ID]:
			add("step %q: duplicate id", s.ID)
		}
		seen[s.ID] = true
		wrap(fmt.Sprintf("step %q", s.ID), page.SafeName(s.ID))
	}
	for _, s := range b.Steps {
		where := fmt.Sprintf("step %q", s.ID)
		if s.Next != "" && !seen[s.Next] {
			add("%s: next %q is not a step", where, s.Next)
		}
		if !slices.Contains([]string{"", "none", "human"}, s.Gate) {
			add("%s: gate %q must be none or human", where, s.Gate)
		}
		if !slices.Contains([]string{"", "plan", "execution", "validation"}, s.Role) {
			add("%s: role %q must be plan, execution or validation", where, s.Role)
		}
		if s.Owner != "" {
			if !ownerRE.MatchString(s.Owner) {
				add("%s: owner %q must be github:<login>", where, s.Owner)
			} else {
				wrap(where+" owner", page.SafeName(s.Owner))
			}
		}
		wrap(where, s.Limits.validate())
		// A card of 0 units runs beside those that fill a wip of 1: each needs its own tree.
		if b.Workspace == "" && b.Limits(s.ID).Units() == 0 {
			add("%s: weight = 0 needs the workspace hook", where)
		}
		for _, a := range s.Agents {
			wrap(where, b.agentErr(a.Name))
			for _, c := range a.When {
				wrap(fmt.Sprintf("%s agent %q when", where, a.Name), b.checkErr(c.Check))
			}
		}
		for _, c := range slices.Concat(s.Enter, s.Exit) {
			wrap(where, b.checkErr(c.Check))
		}
	}
	if cycle := b.agentlessCycle(); cycle != nil {
		add("steps %s form a cycle with no agent: a card would loop forever", strings.Join(cycle, " → "))
	}
	return errs
}

func (l Limits) validate() error {
	var errs []error
	if l.MaxAttempts != nil && *l.MaxAttempts < 1 {
		errs = append(errs, fmt.Errorf("max_attempts must be at least 1"))
	}
	if l.MaxResumes != nil && *l.MaxResumes < 0 {
		errs = append(errs, fmt.Errorf("max_resumes must not be negative"))
	}
	if l.Timeout != nil && *l.Timeout <= 0 {
		errs = append(errs, fmt.Errorf("timeout must be positive"))
	}
	if l.CheckTimeout != nil && *l.CheckTimeout <= 0 {
		errs = append(errs, fmt.Errorf("check_timeout must be positive"))
	}
	if l.OnExhausted != nil && *l.OnExhausted != "awaiting_human" && *l.OnExhausted != "failed" {
		errs = append(errs, fmt.Errorf("on_exhausted %q must be awaiting_human or failed", *l.OnExhausted))
	}
	if l.Weight != nil && *l.Weight < 0 {
		errs = append(errs, fmt.Errorf("weight must not be negative"))
	}
	return errors.Join(errs...)
}

// agentlessCycle returns the steps of a `next` cycle in which no step has an agent.
func (b *Board) agentlessCycle() []string {
	byID := map[string]Step{}
	for _, s := range b.Steps {
		byID[s.ID] = s
	}
	for _, start := range b.Steps {
		var path []string
		for s, ok := start, true; ok && len(s.Agents) == 0; s, ok = byID[s.Next] {
			if i := slices.Index(path, s.ID); i >= 0 {
				return append(path[i:], s.ID)
			}
			path = append(path, s.ID)
		}
	}
	return nil
}

// ValidOwner reports whether owner is github:<login>, as a step owner or an assignee
// must be: it reaches page envelopes, so it must also survive the store's scrub.
func ValidOwner(owner string) bool { return ownerRE.MatchString(owner) && page.SafeName(owner) == nil }

// Step returns the step with this id.
func (b *Board) Step(id string) (Step, bool) {
	i := slices.IndexFunc(b.Steps, func(s Step) bool { return s.ID == id })
	if i < 0 {
		return Step{}, false
	}
	return b.Steps[i], true
}

// StepIDs lists the step ids in board order.
func (b *Board) StepIDs() []string {
	out := make([]string, len(b.Steps))
	for i, s := range b.Steps {
		out[i] = s.ID
	}
	return out
}

// Limits resolves a step's limits: the step's own, then [defaults], then the engine's.
func (b *Board) Limits(step string) Resolved {
	r := engineDefaults
	s, _ := b.Step(step)
	for _, l := range []Limits{b.Defaults, s.Limits} {
		if l.MaxAttempts != nil {
			r.MaxAttempts = *l.MaxAttempts
		}
		if l.MaxResumes != nil {
			r.MaxResumes = *l.MaxResumes
		}
		if l.Timeout != nil {
			r.Timeout = time.Duration(*l.Timeout)
		}
		if l.CheckTimeout != nil {
			r.CheckTimeout = time.Duration(*l.CheckTimeout)
		}
		if l.OnExhausted != nil {
			r.OnExhausted = *l.OnExhausted
		}
		if l.Weight != nil {
			r.Weight = *l.Weight
		}
	}
	return r
}

// Agent resolves .berimbau/agents/<name>, run as is and hashed as its file, or
// .berimbau/agents/<name>.md, run by the board's runner and hashed with it.
func (b *Board) Agent(name string) (argv []string, sha string, err error) {
	return b.resolve("agents", "agent", name)
}

// Check resolves .berimbau/checks/<name> or .berimbau/checks/<name>.md, as Agent does.
func (b *Board) Check(name string) (argv []string, err error) {
	argv, _, err = b.resolve("checks", "check", name)
	return argv, err
}

func (b *Board) agentErr(name string) error {
	_, _, err := b.Agent(name)
	return err
}

func (b *Board) checkErr(name string) error {
	_, err := b.Check(name)
	return err
}

// resolve finds dir/<name> or dir/<name>.md, never both. A .md runs as
// [runner, what, md]; its hash covers the runner and the md, each length-prefixed,
// so a change to either one gives a new hash.
func (b *Board) resolve(dir, what, name string) (argv []string, sha string, err error) {
	if err := page.SafeName(name); err != nil {
		return nil, "", fmt.Errorf("%s %w", what, err)
	}
	rel := filepath.Join(".berimbau", dir, name)
	md, err := filepath.Abs(filepath.Join(b.Root, rel+".md"))
	if err != nil {
		return nil, "", err
	}
	mdInfo, mdErr := os.Stat(md)
	if errors.Is(mdErr, os.ErrNotExist) {
		path, err := b.executable(dir, what, name)
		if err != nil {
			return nil, "", err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		sum := sha256.Sum256(data)
		return []string{path}, hex.EncodeToString(sum[:]), nil
	}
	switch {
	case mdErr != nil:
		return nil, "", fmt.Errorf("%s %q: %w", what, name, mdErr)
	case !mdInfo.Mode().IsRegular():
		return nil, "", fmt.Errorf("%s %q: %s.md is not a regular file", what, name, rel)
	}
	if _, err := os.Lstat(filepath.Join(b.Root, rel)); !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("%s %q: both %s and %s.md exist; keep one", what, name, rel, rel)
	}
	if b.Runner == "" {
		return nil, "", fmt.Errorf("%s %q: %s.md needs runner = \"<name>\" in board.toml", what, name, rel)
	}
	runner, err := b.executable("runners", "runner", b.Runner)
	if err != nil {
		return nil, "", err
	}
	h := sha256.New()
	h.Write([]byte("berimbau-agent/1\x00"))
	for _, path := range []string{runner, md} {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", err
		}
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(data))))
		h.Write(data)
	}
	return []string{runner, what, md}, hex.EncodeToString(h.Sum(nil)), nil
}

func (b *Board) executable(dir, what, name string) (string, error) {
	if err := page.SafeName(name); err != nil {
		return "", fmt.Errorf("%s %w", what, err)
	}
	rel := filepath.Join(".berimbau", dir, name)
	path, err := filepath.Abs(filepath.Join(b.Root, rel))
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("%s %q: %s does not exist", what, name, rel)
	case err != nil:
		return "", fmt.Errorf("%s %q: %w", what, name, err)
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
		return "", fmt.Errorf("%s %q: %s is not an executable file", what, name, rel)
	}
	return path, nil
}

// WorkspaceHook is the workspace hook's absolute path, or "" when the board has none.
func (b *Board) WorkspaceHook() string {
	if b.Workspace == "" {
		return ""
	}
	path, _ := filepath.Abs(filepath.Join(b.Root, b.Workspace))
	return path
}

func (b *Board) workspaceErr() error {
	if !filepath.IsLocal(b.Workspace) {
		return fmt.Errorf("%q must be a path inside the project, relative to it", b.Workspace)
	}
	fi, err := os.Stat(b.WorkspaceHook())
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%s does not exist", b.Workspace)
	case err != nil:
		return err
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
		return fmt.Errorf("%s is not an executable file", b.Workspace)
	}
	return nil
}

// Parse reads the step ids and their agent entries from a board.toml that is not in a
// checkout's files, and nothing else: it validates nothing (Load does), and the Board
// it returns has no Root.
func Parse(data []byte) (*Board, error) {
	var in struct {
		Steps []struct {
			ID     string       `toml:"id"`
			Agents []AgentEntry `toml:"agents"`
		} `toml:"step"`
		Repos map[string]toml.Primitive `toml:"repos"`
	}
	md, err := toml.Decode(string(data), &in)
	if err != nil {
		return nil, fmt.Errorf("board: %w", err)
	}
	b := &Board{RawRepos: in.Repos}
	if errs := b.decodeRepos(md); len(errs) > 0 {
		return nil, fmt.Errorf("board: %w", errors.Join(errs...))
	}
	b.RawRepos = nil
	for _, s := range in.Steps {
		b.Steps = append(b.Steps, Step{ID: s.ID, Agents: s.Agents})
	}
	return b, nil
}

// MinEngine reads min_engine from a board.toml and nothing else, so an engine learns
// it is too old for a board it cannot otherwise read.
func MinEngine(data []byte) (string, error) {
	var b struct {
		MinEngine string `toml:"min_engine"`
	}
	if _, err := toml.Decode(string(data), &b); err != nil {
		return "", fmt.Errorf("board: %w", err)
	}
	if b.MinEngine != "" && !versionRE.MatchString(b.MinEngine) {
		return "", fmt.Errorf("board: "+minEngineWants, b.MinEngine)
	}
	return b.MinEngine, nil
}

// IsVersion reports whether v is a version EngineBelow orders.
func IsVersion(v string) bool { return versionRE.MatchString(v) }

// EngineBelow reports whether engine version v is older than min. A version is a
// release, MAJOR.MINOR.PATCH, or a build of a later commit of main,
// MAJOR.MINOR.PATCH-N-gCOMMIT: N commits after that release, so above it and below
// the next one. The commit does not order. Either one being neither counts as below:
// the engine cannot tell it may run. The one exception is "dev", a developer's build,
// which meets any min.
func EngineBelow(v, min string) bool {
	if v == "dev" {
		return false
	}
	have, need := versionRE.FindStringSubmatch(v), versionRE.FindStringSubmatch(min)
	if have == nil || need == nil {
		return true
	}
	for i := 1; i < len(have); i++ {
		h, _ := strconv.Atoi(have[i]) // a release has no N: "" reads as 0
		n, _ := strconv.Atoi(need[i])
		if h != n {
			return h < n
		}
	}
	return false
}

// Package contract is the agent and check contract: the run directory
// files the engine and the supervisor exchange, the environment a run gets, and
// what an exit means.
//
// Under .berimbau/runs/ (git-ignored, never shared): .lock; <card>/card.md;
// <card>/<run>/ for an agent run; <card>/jobs/<key>/<phase>-<entry>-<index>/ for a
// check job; <card>/feedback/<event id>.txt for a failed check or a reject;
// <card>/workspace and workspace.log.
//
// An agent writes its run directory, so nothing the engine reads from one may block:
// only regular files are opened, with O_NONBLOCK|O_NOFOLLOW (see openRegular). Any
// other kind of file is refused with ErrNotRegular.
package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/stamp"
)

// Files of a run or job directory.
const (
	SpecFile       = "spec.json"
	ProcFile       = "proc.json"
	ExitFile       = "exit.json"
	MetaFile       = "meta.json"
	ProgressFile   = "progress.json"
	UsageFile      = "usage.json"
	SupervisorLog  = "supervisor.log"
	SupervisorLock = "supervisor.lock"
	LaunchErrFile  = "launch_error.txt" // local: why the launch stopped before proc.json, for the interrupted event
	HomeDir        = "home"
	HeadFile       = "head.json" // local: written by tick at launch, never read by the supervisor
)

// ErrNotRegular is what a read of a file in a run, job or feedback directory wraps
// when the file is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

// MaxMeta is the largest meta.json read.
const MaxMeta = 256 << 10

// MaxProgress is the largest progress.json read.
const MaxProgress = 16 << 10

// MaxUsage is the largest usage.json read.
const MaxUsage = 16 << 10

// Spec is what the engine asks the supervisor to run.
type Spec struct {
	Argv     []string      `json:"argv"`
	Dir      string        `json:"dir"`
	Env      []string      `json:"env"` // complete and already clean
	Timeout  time.Duration `json:"timeout_ns"`
	Grace    time.Duration `json:"grace_ns"`
	LaunchBy stamp.Wall    `json:"launch_by"` // for humans, and the fallback when LaunchByMono is absent
	// LaunchByMono is what the supervisor and the tick compare: the wall clock can step
	// backwards, this cannot. Zero in a spec.json written before it existed.
	LaunchByMono proc.Instant `json:"launch_by_mono,omitzero"`
	Stdout       string       `json:"stdout"` // relative to the run directory unless absolute
	Stderr       string       `json:"stderr"`
	// Contain is what the run may use, on top of the cgroup scope it lives in. Zero
	// asks for no limit.
	Contain Contain `json:"contain,omitzero"`
}

// Contain is the limits of one run's cgroup scope; zero is no limit.
type Contain struct {
	Tasks      int `json:"tasks,omitempty"`       // run_tasks_max
	CPUPercent int `json:"cpu_percent,omitempty"` // run_cpu_percent
}

// Proc is what the supervisor started. Agent is the zero ProcID when nothing could
// be executed; exit.json then already holds the reason.
type Proc struct {
	Supervisor event.ProcID `json:"supervisor"`
	Agent      event.ProcID `json:"agent"`
	StartedAt  stamp.Wall   `json:"started_at"`
	Deadline   stamp.Wall   `json:"deadline"` // zero without a timeout; for humans
	// DeadlineMono is the supervisor's monotonic reading at start plus the timeout: what
	// the engine's backstop judges. TimeoutMs is the timeout itself, so no one subtracts
	// two wall stamps to learn it. Both are zero without a timeout, and in a proc.json
	// from a binary that predates them.
	DeadlineMono proc.Instant `json:"deadline_mono,omitzero"`
	TimeoutMs    int64        `json:"timeout_ms,omitempty"`
	// Cgroup is the supervisor's cgroup path when the run lives in its own scope;
	// ContainOff is why it does not. Both are empty in a proc.json from before.
	Cgroup     string `json:"cgroup,omitempty"`
	ContainOff string `json:"contain_off,omitempty"`
}

// PGID is the agent's process group: the agent leads its own group.
func (p Proc) PGID() int { return p.Agent.PID }

// Exit is how a run ended.
type Exit struct {
	Code     int        `json:"code"`
	Signal   string     `json:"signal"` // lowercase name ("term", "kill") when a signal ended the agent
	Err      string     `json:"err"`    // set with CodeExecFailed
	TimedOut bool       `json:"timed_out"`
	Stopped  bool       `json:"stopped"`
	Killed   bool       `json:"killed"` // TERM was not enough within Grace
	EndedAt  stamp.Wall `json:"ended_at"`
	// DurationMs is from Proc.StartedAt to EndedAt on the supervisor's monotonic
	// clock. It is nil in an exit.json written before the field existed.
	DurationMs *int64 `json:"duration_ms,omitempty"`
	// EndedMono is the supervisor's monotonic reading at the end, which orders ends
	// that EndedAt cannot: the wall clock can step backwards. It is zero in an
	// exit.json written before the field existed.
	EndedMono proc.Instant `json:"ended_mono,omitzero"`
	// Reaped is how many processes besides the agent the end-of-run kill found in the
	// run's cgroup. TaskLimit is the run_tasks_max the run hit, 0 when it did not.
	Reaped    int `json:"reaped,omitempty"`
	TaskLimit int `json:"task_limit,omitempty"`
}

// Ms is how long the run took: DurationMs, or without it the wall-clock time from
// started to EndedAt.
func (e Exit) Ms(started stamp.Wall) int64 {
	if e.DurationMs != nil {
		return *e.DurationMs
	}
	return WallMs(started, e.EndedAt)
}

// WallMs is the wall-clock time from one read to another, 0 when from is unknown or
// after to: the wall clock can step back between two reads.
func WallMs(from, to stamp.Wall) int64 {
	if from.IsZero() {
		return 0
	}
	return max(0, to.WallClock().Sub(from.WallClock()).Milliseconds())
}

// Meta is the optional meta.json an agent writes. The engine stores it, never runs it.
type Meta struct {
	Resume      string        `json:"resume"`
	ResumeToken string        `json:"resume_token"`
	Fingerprint string        `json:"fingerprint"`
	Usage       *event.Usage  `json:"usage"`
	Models      []event.Usage `json:"models"` // per-model rows; the engine keeps at most 8
	Text        MetaText      `json:"text"`
	// FeedbackUnread says no agent read this run's feedback: a refusal or a usage limit.
	FeedbackUnread bool `json:"feedback_unread"`
	// NotBefore is, with exit 76, the Unix time in seconds before which no agent could
	// run; 0 without one. ReadMeta reads a value that is not a positive integer as 0.
	NotBefore int64 `json:"not_before,omitempty"`
}

// MetaText is the free text an agent leaves for the run record. The engine stores
// it in run_ended text sections, capped, and never reads it back except Card: on a
// done run it becomes the card's body.
type MetaText struct {
	Summary   string `json:"summary"`
	Decisions string `json:"decisions"`
	Changes   string `json:"changes"`
	Card      string `json:"card"`
}

// Head is head.json: the directory a run started in and the commit it had there, ""
// without one.
type Head struct {
	Dir  string `json:"dir"`
	Head string `json:"head"`
}

// WriteHead writes head.json atomically.
func WriteHead(dir string, h Head) error {
	return writeJSON(filepath.Join(dir, HeadFile), h, os.Rename)
}

// ReadHead returns an error matching fs.ErrNotExist when there is no head.json.
func ReadHead(dir string) (Head, error) { return readJSON[Head](filepath.Join(dir, HeadFile)) }

// Approval is one entry of approvals.json (BERIMBAU_APPROVALS): a person passed the
// gate of Step, judging Run, whose meta.json fingerprint was Fingerprint, raw.
type Approval struct {
	Event       string     `json:"event"`
	Step        string     `json:"step"`
	By          string     `json:"by"`
	At          stamp.Wall `json:"at"`
	Run         *string    `json:"run"`
	Fingerprint string     `json:"fingerprint"`
}

// WriteSpec writes spec.json atomically.
func WriteSpec(dir string, s Spec) error {
	return writeJSON(filepath.Join(dir, SpecFile), s, os.Rename)
}

// CreateProc publishes proc.json whole and only once: it fails with fs.ErrExist
// when the file is already there.
func CreateProc(dir string, p Proc) error {
	return writeJSON(filepath.Join(dir, ProcFile), p, os.Link)
}

// WriteExit writes exit.json atomically and durably.
func WriteExit(dir string, e Exit) error {
	return writeJSON(filepath.Join(dir, ExitFile), e, os.Rename)
}

// ReadSpec, ReadProc and ReadExit return an error matching fs.ErrNotExist when the
// file is not there yet.
func ReadSpec(dir string) (Spec, error) { return readJSON[Spec](filepath.Join(dir, SpecFile)) }
func ReadProc(dir string) (Proc, error) { return readJSON[Proc](filepath.Join(dir, ProcFile)) }
func ReadExit(dir string) (Exit, error) { return readJSON[Exit](filepath.Join(dir, ExitFile)) }

// ReadMeta reads the agent's meta.json. A missing file is an empty Meta; a file over
// MaxMeta or not shaped like Meta is an error.
func ReadMeta(runDir string) (Meta, error) {
	f, err := openRegular(filepath.Join(runDir, MetaFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Meta{}, nil
	}
	if err != nil {
		return Meta{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxMeta+1))
	if err != nil {
		return Meta{}, err
	}
	if len(b) > MaxMeta {
		return Meta{}, fmt.Errorf("contract: %s is over %d bytes", MetaFile, MaxMeta)
	}
	// The outer NotBefore takes the key, so that an odd value cannot make the rest of
	// the file unreadable.
	var m struct {
		Meta
		NotBefore json.RawMessage `json:"not_before"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return Meta{}, fmt.Errorf("contract: %s: %w", MetaFile, err)
	}
	if n, err := strconv.ParseInt(string(m.NotBefore), 10, 64); err == nil && n > 0 {
		m.Meta.NotBefore = n
	}
	return m.Meta, nil
}

// ReadProgress returns the agent's progress.json when it is a regular file of at most
// MaxProgress bytes holding a JSON object, and nil otherwise. The agent rewrites it
// while it runs, so a missing, torn or odd file is no error: there is no progress to
// show.
func ReadProgress(runDir string) json.RawMessage {
	b := readSmall(filepath.Join(runDir, ProgressFile), MaxProgress)
	var obj map[string]json.RawMessage
	if b == nil || json.Unmarshal(b, &obj) != nil || obj == nil {
		return nil
	}
	return b
}

// ReadUsage returns the models rows of a check's usage.json, {"models": [Usage...]},
// when it is a regular file of at most MaxUsage bytes shaped like that, and nil
// otherwise. A check that left no usage, or a bad one, spent nothing on record.
func ReadUsage(jobDir string) []event.Usage {
	b := readSmall(filepath.Join(jobDir, UsageFile), MaxUsage)
	var u struct {
		Models []event.Usage `json:"models"`
	}
	if b == nil || json.Unmarshal(b, &u) != nil {
		return nil
	}
	return u.Models
}

// openRegular opens path for reading when it is a regular file. An agent writes the
// directory, and a FIFO opened for reading blocks until a writer comes, so the open is
// O_NONBLOCK; O_NOFOLLOW keeps a symlink from leading elsewhere. A file of any other
// kind, a symlink included, is refused with an error wrapping ErrNotRegular and naming
// path.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("contract: %s: %w", path, ErrNotRegular)
	}
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("contract: %s: %w", path, ErrNotRegular)
	}
	return f, nil
}

// MaxLog is the most the engine reads of a job's stdout or stderr log.
const MaxLog = 64 << 20

// ReadRegular reads path when it is a regular file of at most max bytes. A missing
// file matches fs.ErrNotExist, another kind of file ErrNotRegular.
func ReadRegular(path string, max int) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, fmt.Errorf("contract: %s is over %d bytes", path, max)
	}
	return b, nil
}

// readSmall reads path when it is a regular file of at most max bytes, and returns nil
// otherwise.
func readSmall(path string, max int) []byte {
	b, err := ReadRegular(path, max)
	if err != nil {
		return nil
	}
	return b
}

func readJSON[T any](path string) (T, error) {
	var v T
	f, err := openRegular(path)
	if err != nil {
		return v, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return v, fmt.Errorf("contract: %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return v, fmt.Errorf("contract: %s: %w", path, err)
	}
	return v, nil
}

// writeJSON writes v to a synced temp file next to path, then publishes it with
// rename (replace) or link (create only).
func writeJSON(path string, v any, publish func(tmp, path string) error) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := publish(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

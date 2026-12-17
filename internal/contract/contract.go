// Package contract is the agent and check contract: the run directory
// files the engine and the supervisor exchange, the environment a run gets, and
// what an exit means.
//
// Under .berimbau/runs/ (git-ignored, never shared): .lock; <card>/card.md;
// <card>/<run>/ for an agent run; <card>/jobs/<key>/<phase>-<entry>-<index>/ for a
// check job; <card>/feedback/<event id>.txt for a failed check or a reject;
// <card>/workspace and workspace.log.
package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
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
	HomeDir        = "home"
	HeadFile       = "head.json" // local: written by tick at launch, never read by the supervisor
)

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
}

// Proc is what the supervisor started. Agent is the zero ProcID when nothing could
// be executed; exit.json then already holds the reason.
type Proc struct {
	Supervisor event.ProcID `json:"supervisor"`
	Agent      event.ProcID `json:"agent"`
	StartedAt  stamp.Wall   `json:"started_at"`
	Deadline   stamp.Wall   `json:"deadline"` // zero without a timeout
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
	// Resources is what the kernel counted for the run. It is nil when nothing was
	// executed and in an exit.json written before the field existed.
	Resources *Resources `json:"resources,omitempty"`
}

// Resources is the rusage of the agent and the descendants that were waited for,
// and the machine's load around the run. It stays in the run files, never in an event.
type Resources struct {
	UserMs       int64    `json:"user_ms"`
	SysMs        int64    `json:"sys_ms"`
	PeakRSSBytes int64    `json:"peak_rss_bytes"` // the largest single process, not the tree
	ReadBytes    int64    `json:"read_bytes"`     // disk blocks read, not bytes passed to read
	WriteBytes   int64    `json:"write_bytes"`
	Load1Start   *float64 `json:"load1_start,omitempty"` // nil when not readable
	Load1End     *float64 `json:"load1_end,omitempty"`
}

// KeptCheck is where a check's exit.json is kept once its job directory is gone.
func KeptCheck(runs, card, eventID, phase string, index int) string {
	return filepath.Join(runs, card, "checks", fmt.Sprintf("%s-%s-%d.json", eventID, phase, index))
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

// ReadKept reads a check's kept exit.json, at a KeptCheck path.
func ReadKept(path string) (Exit, error) { return readJSON[Exit](path) }

// ReadMeta reads the agent's meta.json. A missing file is an empty Meta; a file over
// MaxMeta or not shaped like Meta is an error.
func ReadMeta(runDir string) (Meta, error) {
	f, err := os.Open(filepath.Join(runDir, MetaFile))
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
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return Meta{}, fmt.Errorf("contract: %s: %w", MetaFile, err)
	}
	return m, nil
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

// readSmall reads path when it is a regular file of at most max bytes, and returns nil
// otherwise. It never blocks on a FIFO and does not follow a symlink.
func readSmall(path string, max int) []byte {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil || len(b) > max {
		return nil
	}
	return b
}

func readJSON[T any](path string) (T, error) {
	var v T
	b, err := os.ReadFile(path)
	if err != nil {
		return v, err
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

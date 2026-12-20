package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"berimbau/internal/contract"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

// A runner is asked `<runner> can-run agent|check <file.md>` before auto_take or take
// takes a free card: exit 0, this machine can run it; exit canRunNo, it cannot, and
// stdout says why; anything else is no answer, and the card is taken. Only a runner with
// the marker line is ever started: one that ignores its arguments would run.
const (
	canRunMarker  = "# berimbau-runner: can-run"
	canRunPrefix  = 4096 // how far into the runner file the marker is looked for
	canRunNo      = 75
	canRunTimeout = 30 * time.Second
	canRunKept    = 5 * time.Minute
	canRunText    = 500 // runes of reasons kept
)

// CanRun keeps the answers of the runners, in memory only: what a machine can run is
// never stored. It is safe for concurrent use.
type CanRun struct {
	now     func() time.Time // its monotonic reading ages the answers
	timeout time.Duration
	mu      sync.Mutex
	answers map[canRunKey]*canRunAnswer
}

type canRunKey struct {
	root, agent, env string
	isolated         bool
}

// canRunAnswer is locked while its runner is asked, so one question starts one process.
type canRunAnswer struct {
	mu      sync.Mutex
	at      time.Time // zero: never asked
	cannot  bool
	reasons string
	failed  string // why there is no answer
}

// NewCanRun is an empty cache on the clock now; nil means time.Now.
func NewCanRun(now func() time.Time) *CanRun {
	if now == nil {
		now = time.Now
	}
	return &CanRun{now: now, timeout: canRunTimeout, answers: map[canRunKey]*canRunAnswer{}}
}

func (c *CanRun) entry(k canRunKey) *canRunAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.answers[k]
	if a == nil {
		a = &canRunAnswer{}
		c.answers[k] = a
	}
	return a
}

// cannotRun reports that no agent of c's step can run on this machine, and why. It may
// start the runner: ask it only for a free card.
func (e *Engine) cannotRun(c state.Card) (reasons string, cannot bool) {
	reasons, cannot, _ = e.askCanRun(c, false)
	return reasons, cannot
}

// askCanRun is cannotRun with the warning for a runner that gave no answer. fresh asks
// again whatever is kept. Which entry of a step runs depends on checks that cannot run
// before a take, so the card is left only when every entry says no.
func (e *Engine) askCanRun(c state.Card, fresh bool) (reasons string, cannot bool, warning string) {
	st, _ := e.d.Board.Step(c.Step)
	var all []string
	for _, entry := range st.Agents {
		argv, sha, err := e.d.Board.Agent(entry.Name)
		// An executable agent has no runner to ask.
		if err != nil || len(argv) != 3 {
			return "", false, ""
		}
		in := contract.EnvInput{Project: e.d.Root, Config: e.d.Config.Path, IsolatedHome: entry.IsolatedHome,
			RunDir: filepath.Join(runsDir(e.d.Root), "can-run"), // never created
			Allow:  e.d.Config.Env["agent:"+entry.Name]}
		env := contract.Env(in, os.LookupEnv)
		a := e.d.CanRun.entry(canRunKey{root: e.d.Root, agent: sha, env: hashPassed(env), isolated: entry.IsolatedHome})
		a.mu.Lock()
		if now := e.d.CanRun.now(); fresh || a.at.IsZero() || now.Sub(a.at) >= canRunKept {
			a.cannot, a.reasons, a.failed = runCanRun(argv, e.d.Root, env, e.d.CanRun.timeout, max(e.d.Config.KillGrace, time.Second))
			a.at = e.d.CanRun.now()
		}
		no, why, failed := a.cannot, a.reasons, a.failed
		a.mu.Unlock()
		if !no {
			if failed != "" {
				warning = fmt.Sprintf("can-run: no answer about agent %s, taking the card: %s", entry.Name, failed)
			}
			return "", false, warning
		}
		all = append(all, entry.Name+": "+why)
	}
	if len(all) == 0 {
		return "", false, ""
	}
	return capRunes(strings.Join(all, "; "), canRunText), true, ""
}

// hashPassed hashes what the runner gets from this process: PATH, HOME and the allowed
// variables, not the contract's own.
func hashPassed(env []string) string {
	passed := slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "BERIMBAU_") })
	sum := sha256.Sum256([]byte(strings.Join(passed, "\x00")))
	return hex.EncodeToString(sum[:])
}

// runCanRun asks the runner argv = [runner, what, md], if its file has the marker.
func runCanRun(argv []string, dir string, env []string, timeout, grace time.Duration) (cannot bool, reasons, failed string) {
	marked, err := hasCanRunMarker(argv[0])
	if err != nil {
		return false, "", err.Error()
	}
	if !marked {
		return false, "", ""
	}
	var out bytes.Buffer
	cmd := &exec.Cmd{Path: argv[0], Args: []string{argv[0], "can-run", argv[1], argv[2]}, Dir: dir, Env: env,
		Stdout: &cappedWriter{w: &out, left: 4 * canRunText}}
	err = proc.RunGroup(cmd, timeout, grace)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return false, "", ""
	case errors.As(err, &exit) && exit.ExitCode() == canRunNo:
		return true, oneLine(out.String()), ""
	}
	return false, "", err.Error()
}

func hasCanRunMarker(runner string) (bool, error) {
	f, err := os.Open(runner)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, canRunPrefix))
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(strings.Split(string(head), "\n"), func(l string) bool {
		return strings.TrimRight(l, " \t\r") == canRunMarker
	}), nil
}

// cappedWriter keeps the first left bytes and takes the rest, so the runner never blocks.
type cappedWriter struct {
	w    io.Writer
	left int
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	n := min(len(p), c.left)
	c.left -= n
	if _, err := c.w.Write(p[:n]); err != nil {
		return 0, err
	}
	return len(p), nil
}

// oneLine is the runner's reasons as one printable line.
func oneLine(s string) string {
	var lines []string
	for l := range strings.Lines(strings.ToValidUTF8(s, "")) {
		l = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, l))
		if l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "the runner gave no reason"
	}
	return capRunes(strings.Join(lines, "; "), canRunText)
}

func capRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

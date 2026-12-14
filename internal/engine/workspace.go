package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"berimbau/internal/atomicfile"
	"berimbau/internal/board"
	"berimbau/internal/contract"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

// The workspace a hook prepared for a card is a fact about this checkout, so it lives
// in a local file and not in an event: runs/<card>/workspace holds its directory.
// runs/<card>/workspace.log keeps the output of the last hook run that failed.
const (
	workspaceName    = "workspace"
	workspaceLogName = "workspace.log"
)

// readWorkspace is the directory recorded for card, "" when none is.
func readWorkspace(runs, card string) (string, error) {
	b, err := os.ReadFile(filepath.Join(runs, card, workspaceName))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(b)), err
}

// usableWorkspace is dir when it is a directory, "" otherwise (any stat failure counts
// as gone): the tree may have been moved or deleted since the hook recorded it, and
// the hook's prepare is idempotent, so the next job prepares it again.
func usableWorkspace(dir string) string {
	if dir == "" {
		return ""
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// maxHookTail is how much of a failed hook's stderr the tick prints.
const maxHookTail = 2 << 10

// prepareWorkspace runs the hook's prepare and records the directory it printed. A
// hook that fails parks the card; its stderr stays on this machine, in the tick's
// warning and in workspace.log (brief §3), and the event names only the failure.
func (t *ticker) prepareWorkspace(ctx context.Context, c state.Card, a PrepareWorkspace, ct *CardTick) error {
	stdout, stderr, err := t.runHook(c, "prepare", a.Timeout)
	var dir string
	if err == nil {
		dir, err = preparedDir(stdout)
	}
	if err == nil {
		path := filepath.Join(t.cardDir(c.ID), workspaceName)
		return atomicfile.Write(path, []byte(dir+"\n"), 0o644)
	}
	logPath := filepath.Join(t.cardDir(c.ID), workspaceLogName)
	if werr := os.WriteFile(logPath, append(stdout, stderr...), 0o600); werr != nil {
		ct.warn("workspace prepare: cannot keep its output: %v", werr)
	}
	ct.warn("workspace prepare failed: %v\n%s", err, tail(string(stderr), maxHookTail))
	rel, _ := filepath.Rel(t.e.d.Root, logPath)
	detail := fmt.Sprintf("`%s prepare %s` failed: %v; its output is in %s", t.e.d.Board.Workspace, c.ID, err, rel)
	d := event.ParkedData{Status: string(state.AwaitingHuman), Reason: ReasonWorkspaceFailed}
	return t.append(ctx, t.event(c, event.Parked, nil, d, textOf("detail", detail)))
}

// preparedDir is the last line the hook printed, which must name a directory by its
// absolute path.
func preparedDir(stdout []byte) (string, error) {
	lines := strings.Split(strings.TrimRight(string(stdout), "\n"), "\n")
	dir := strings.TrimSpace(lines[len(lines)-1])
	switch fi, err := os.Stat(dir); {
	case dir == "":
		return "", errors.New("it printed no directory")
	case !filepath.IsAbs(dir):
		return "", fmt.Errorf("its last line %q is not an absolute path", dir)
	case err != nil || !fi.IsDir():
		return "", fmt.Errorf("its last line %q is not a directory", dir)
	}
	return filepath.Clean(dir), nil
}

// releaseWorkspace runs the hook's release once: the record goes whatever the hook
// does, and a failure is only a warning.
func (t *ticker) releaseWorkspace(c state.Card, a ReleaseWorkspace, ct *CardTick) error {
	if t.e.d.Board.Workspace == "" {
		ct.warn("workspace %s: the board has no workspace hook to release it; it is forgotten", a.Dir)
	} else if _, stderr, err := t.runHook(c, "release", a.Timeout); err != nil {
		ct.warn("workspace release of %s failed: %v\n%s", a.Dir, err, tail(string(stderr), maxHookTail))
	}
	return os.Remove(filepath.Join(t.cardDir(c.ID), workspaceName))
}

// repoOf is what c's jobs and hook are told of its repository. A card naming one the
// board lacks keeps its name (only its release runs), so it never reads as the hub.
func (t *ticker) repoOf(c state.Card) (name, remote, test string) {
	name, r, _ := t.e.d.Board.Repo(c.Repo)
	return name, r.Remote, r.Test
}

// repoGone is why c cannot run a job on b, "" when b has its repository.
func repoGone(c state.Card, b *board.Board) string {
	name, _, ok := b.Repo(c.Repo)
	if ok {
		return ""
	}
	return fmt.Sprintf("repository %q is not in board.toml", name)
}

// runHook runs `<hook> <verb> <card>` in the project, in a process group of its own,
// for at most timeout.
func (t *ticker) runHook(c state.Card, verb string, timeout time.Duration) (stdout, stderr []byte, err error) {
	if err := os.MkdirAll(t.cardDir(c.ID), 0o755); err != nil {
		return nil, nil, err
	}
	var out, errOut bytes.Buffer
	hook := t.e.d.Board.WorkspaceHook()
	in := contract.EnvInput{Project: t.e.d.Root, CardID: c.ID, Step: c.Step, Config: t.e.d.Config.Path}
	in.Repo, in.RepoRemote, _ = t.repoOf(c)
	cmd := &exec.Cmd{Path: hook, Args: []string{hook, verb, c.ID}, Dir: t.e.d.Root, Stdout: &out, Stderr: &errOut,
		Env: contract.HookEnv(in, os.LookupEnv)}
	err = proc.RunGroup(cmd, timeout, max(t.e.d.Config.KillGrace, time.Second))
	return out.Bytes(), errOut.Bytes(), err
}

// Package gitrepo is flow.Repo over the git command line. It is the only package
// that runs git.
package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/flow"
	"berimbau/internal/spantrace"
)

// waitDelay is how long a git that ended or was cancelled may keep its pipes open.
const waitDelay = 3 * time.Second

type repo struct{ root string }

// New reads the git checkout that holds root/.berimbau/.
func New(root string) flow.Repo { return repo{root: root} }

// flowDir is .berimbau/ relative to root: "./" makes git read it from root, not from
// the top of the work tree.
const flowDir = "./.berimbau"

// notFlow are the directories under .berimbau/ that berimbau itself writes: they are
// never part of the flow, so they never make it dirty, whether or not the project's
// .gitignore lists them (else a project without one would hold every card flow_dirty).
var notFlow = []string{":(exclude).berimbau/runs", ":(exclude).berimbau/store"}

func (r repo) Local(ctx context.Context) (flow.Local, error) {
	if inside, err := r.git(ctx, "rev-parse", "--is-inside-work-tree"); err != nil || inside != "true" {
		return flow.Local{Problem: flow.NotGit}, ctx.Err()
	}
	commit, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return flow.Local{Problem: flow.Uncommitted}, ctx.Err()
	}
	tree, err := r.git(ctx, "rev-parse", "--verify", "--quiet", "HEAD:"+flowDir)
	if err != nil {
		return flow.Local{Commit: commit, Problem: flow.Uncommitted}, ctx.Err()
	}
	changes, err := r.git(ctx, append([]string{"status", "--porcelain", "--untracked-files=all", "--", ".berimbau"}, notFlow...)...)
	if err != nil {
		return flow.Local{}, err
	}
	l := flow.Local{Tree: tree, Commit: commit}
	if changes != "" {
		l.Problem = flow.Dirty
	}
	return l, nil
}

func (r repo) Fetch(ctx context.Context) error {
	if _, ok, err := r.upstream(ctx); err != nil || !ok {
		return err
	}
	_, err := r.git(ctx, "fetch", "--quiet")
	return err
}

func (r repo) Upstream(ctx context.Context) (flow.Ref, error) {
	commit, ok, err := r.upstream(ctx)
	if err != nil {
		return flow.Ref{}, err
	}
	if !ok {
		if commit, err = r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
			return flow.Ref{}, err
		}
	}
	tree, err := r.git(ctx, "rev-parse", "--verify", "--quiet", commit+":"+flowDir)
	if err != nil {
		return flow.Ref{}, fmt.Errorf("flow: upstream commit %s has no .berimbau/", flow.Short(commit))
	}
	return flow.Ref{Commit: commit, Tree: tree}, nil
}

// upstream is the commit of @{u}; ok is false when the branch has none.
func (r repo) upstream(ctx context.Context) (commit string, ok bool, err error) {
	commit, err = r.git(ctx, "rev-parse", "--verify", "--quiet", "@{upstream}^{commit}")
	if err != nil {
		return "", false, ctx.Err()
	}
	return commit, true, nil
}

func (r repo) Diff(ctx context.Context, fromTree, toTree string) (string, error) {
	if fromTree == "" {
		empty, err := r.git(ctx, "hash-object", "-t", "tree", "--stdin") // stdin is empty
		if err != nil {
			return "", err
		}
		fromTree = empty
	}
	out, err := r.run(ctx, "diff", "--no-color", "--no-ext-diff", "--stat", "--patch",
		"--src-prefix=a/.berimbau/", "--dst-prefix=b/.berimbau/", fromTree, toTree)
	return string(out), err
}

func (r repo) IsAncestor(ctx context.Context, a, b string) (bool, error) {
	if _, err := r.git(ctx, "cat-file", "-e", a+"^{commit}"); err != nil {
		return false, ctx.Err()
	}
	_, err := r.git(ctx, "merge-base", "--is-ancestor", a, b)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

func (r repo) FastForward(ctx context.Context) error {
	up, ok, err := r.upstream(ctx)
	switch {
	case err != nil:
		return err
	case !ok:
		return errors.New("flow: the branch has no upstream to fast-forward to")
	}
	head, err := r.git(ctx, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	behind, err := r.IsAncestor(ctx, head, up)
	switch {
	case err != nil:
		return err
	case !behind:
		return flow.ErrDiverged
	}
	_, err = r.git(ctx, "merge", "--ff-only", "--quiet", up)
	return err
}

func (r repo) File(ctx context.Context, tree, name string) ([]byte, error) {
	return r.run(ctx, "cat-file", "blob", tree+":"+name)
}

func (r repo) Changes(ctx context.Context, paths ...string) ([]string, error) {
	out, err := r.run(ctx, append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, paths...)...)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), nil
}

// Commit adds paths first: a commit of paths alone takes no untracked file.
func (r repo) Commit(ctx context.Context, message string, paths ...string) error {
	if _, err := r.git(ctx, append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	_, err := r.git(ctx, append([]string{"commit", "--quiet", "-m", message, "--"}, paths...)...)
	return err
}

// HeadOf asks git in dir. With --verify --quiet, git exits 1 for a HEAD with no commit,
// and 128 outside a repository.
func (r repo) HeadOf(ctx context.Context, dir string) (string, error) {
	head, err := repo{root: dir}.git(ctx, "rev-parse", "--verify", "--quiet", "HEAD")
	var exit *exec.ExitError
	switch {
	case err == nil:
		return head, nil
	case ctx.Err() == nil && errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 128):
		return "", nil
	}
	return "", err
}

func (r repo) UpstreamName(ctx context.Context) (string, error) {
	name, err := r.git(ctx, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
	if err != nil {
		return "", ctx.Err() // no upstream
	}
	return name, nil
}

func (r repo) Commits(ctx context.Context, from, to string) (int, error) {
	out, err := r.git(ctx, "rev-list", "--count", from+".."+to, "--", flowDir)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

func (r repo) Push(ctx context.Context) error {
	_, err := r.git(ctx, "push", "--quiet")
	return err
}

// Create runs no hook: a global core.hooksPath must not reach a throwaway repository.
// The branch is main.
func (r repo) Create(ctx context.Context, message string) error {
	// Either one would make these commands write to a repository that is not r.root.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("flow: %s is set: unset it to create a repository", name)
		}
	}
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"symbolic-ref", "HEAD", "refs/heads/main"},
		{"config", "user.name", "berimbau trial"},
		{"config", "user.email", "trial@berimbau.invalid"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.hooksPath", os.DevNull},
		{"add", "--all"},
		{"commit", "--quiet", "-m", message},
	} {
		if _, err := r.git(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

// Run runs git in dir, as git -C dir, and returns its output, trimmed. It is for
// callers outside the flow, such as upgrade, that must not run git themselves.
func Run(ctx context.Context, dir string, args ...string) (string, error) {
	return repo{root: dir}.git(ctx, args...)
}

// git runs git in root and returns its output, trimmed.
func (r repo) git(ctx context.Context, args ...string) (string, error) {
	out, err := r.run(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

// Origin reads what the clone knows: it never asks the remote. Each git command here
// fails when what it reads is not there (no origin, no origin/HEAD, a detached HEAD).
func (r repo) Origin(ctx context.Context) (flow.Origin, error) {
	o := flow.Origin{Base: "main"}
	if url, err := r.git(ctx, "remote", "get-url", "origin"); err == nil {
		o.URL = url
	}
	if ref, err := r.git(ctx, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		o.Base = strings.TrimPrefix(ref, "origin/")
	} else if branch, err := r.git(ctx, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		o.Base = branch
	}
	return o, ctx.Err()
}

// run reads no input, never prompts and never takes git's optional index lock, so it
// neither hangs on a credential nor races a person's own git command.
func (r repo) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", r.root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	// A child of git (ssh) can outlive it and hold the pipes: a cancelled fetch must
	// not wait for it.
	cmd.WaitDelay = waitDelay
	// ErrWaitDelay alone means git itself succeeded.
	_, sp := spantrace.Start(ctx, spantrace.Git)
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) {
		sp.Add(spantrace.Exit, 0)
	} else {
		sp.Add(spantrace.Exit, spantrace.ExitCode(err))
	}
	sp.End()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.Bytes(), nil
}

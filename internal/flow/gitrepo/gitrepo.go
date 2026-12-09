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
	"strings"

	"berimbau/internal/flow"
)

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
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out.Bytes(), nil
}

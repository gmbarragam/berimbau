// Package flow is the flow version seam: what this checkout's
// .berimbau/ is in git, the Repo interface that reads it, and the pure plan of
// `update`. It runs no git; internal/flow/gitrepo does.
package flow

import (
	"context"
	"errors"
)

// Local is this checkout's .berimbau/: the tree at HEAD and what is wrong with it.
type Local struct {
	Tree    string // `HEAD:.berimbau`; "" when Problem is not_git or uncommitted
	Commit  string // HEAD; "" when Problem is not_git
	Problem string // "" | NotGit | Uncommitted | Dirty
}

// Problems with a checkout's .berimbau/.
const (
	NotGit      = "not_git"     // the project is not in a git work tree
	Uncommitted = "uncommitted" // HEAD has no .berimbau/
	Dirty       = "dirty"       // .berimbau/ differs from HEAD, untracked files included
)

// Ref is a commit and the tree of .berimbau/ in it.
type Ref struct{ Commit, Tree string }

// Origin is where the checkout's repository comes from: what `init` fits a board to.
type Origin struct {
	URL  string // the origin remote's URL; "" without origin
	Base string // origin/HEAD's branch, else the current branch, else main
}

// ErrDiverged is FastForward's refusal: HEAD is not an ancestor of the upstream.
var ErrDiverged = errors.New("flow: diverged")

// Repo reads and moves the checkout's git state.
type Repo interface {
	Local(ctx context.Context) (Local, error)
	Fetch(ctx context.Context) error                                   // no-op without an upstream
	Upstream(ctx context.Context) (Ref, error)                         // @{u}; HEAD when the branch has no upstream
	Diff(ctx context.Context, fromTree, toTree string) (string, error) // fromTree "" diffs from the empty tree
	IsAncestor(ctx context.Context, a, b string) (bool, error)         // an unknown a is no ancestor
	FastForward(ctx context.Context) error                             // merge --ff-only @{u}; ErrDiverged
	File(ctx context.Context, tree, name string) ([]byte, error)       // the blob at <tree>:<name>
	Origin(ctx context.Context) (Origin, error)
	// HeadOf is the HEAD commit of the work tree at dir, which need not be this checkout;
	// "" when dir is not in a repository or has no commit.
	HeadOf(ctx context.Context, dir string) (string, error)
	// UpstreamName is the branch's upstream as "remote/branch"; "" when it has none.
	UpstreamName(ctx context.Context) (string, error)
	// Commits counts the commits of from..to that change .berimbau/.
	Commits(ctx context.Context, from, to string) (int, error)
}

// Publisher is what the guided `init` needs beyond Repo: it commits the board it wrote,
// pushes it when asked, and makes the throwaway repository of its trial card. A Repo
// may implement it.
type Publisher interface {
	// Changes is what `git status` lists under paths, one line each; ignored files are
	// not listed.
	Changes(ctx context.Context, paths ...string) ([]string, error)
	// Commit commits paths and nothing else: what else is staged stays staged.
	Commit(ctx context.Context, message string, paths ...string) error
	Push(ctx context.Context) error
	// Create makes the directory a repository whose first commit holds everything in
	// it, with an author of its own and no signature.
	Create(ctx context.Context, message string) error
}

// Facts are what `update` read before it plans.
type Facts struct {
	Local        Local
	Up           Ref
	Active       Ref  // zero: no active version
	LocalBehind  bool // Local.Commit == Up.Commit, or IsAncestor(Local.Commit, Up.Commit)
	ActiveBehind bool // IsAncestor(Active.Commit, Up.Commit)
	UpBehind     bool // IsAncestor(Up.Commit, Active.Commit): the board runs a newer flow
	ActiveGone   bool // Active.Commit is not in this clone
}

// What a plan does.
const (
	None    = "none"
	Pull    = "pull"
	Publish = "publish"
	Refuse  = "refuse"
)

type Plan struct {
	Action      string // None | Pull | Publish | Refuse
	FastForward bool
	From, To    string // trees: the diff shown; From "" is the empty tree
	Reason      string // why None or Refuse; for a Publish, what the person confirming must know
}

// PlanUpdate decides what `update` does: the first rule below that matches.
func PlanUpdate(f Facts) Plan {
	switch f.Local.Problem {
	case Dirty:
		return refuse("`.berimbau/` has uncommitted changes")
	case NotGit, Uncommitted:
		return refuse("`.berimbau/` is not committed: commit it first")
	}
	if !f.LocalBehind {
		return refuse("branch has diverged from upstream: merge or rebase by hand")
	}
	ff := f.Local.Tree != f.Up.Tree
	switch {
	case f.Active == Ref{}:
		return Plan{Action: Publish, FastForward: ff, To: f.Up.Tree}
	case f.Up.Tree == f.Active.Tree && !ff:
		return Plan{Action: None, Reason: "flow up to date (" + Short(f.Up.Tree) + ")"}
	case f.Up.Tree == f.Active.Tree:
		return Plan{Action: Pull, FastForward: true, From: f.Local.Tree, To: f.Up.Tree}
	case f.ActiveBehind:
		return Plan{Action: Publish, FastForward: ff, From: f.Active.Tree, To: f.Up.Tree}
	case f.ActiveGone:
		return refuse("the active flow's commit " + Short(f.Active.Commit) + " is not in this clone: fetch the branch that has it")
	case f.UpBehind:
		return refuse("upstream is behind the active flow: refusing to roll the board back")
	}
	// Neither is an ancestor of the other: upstream's history was rewritten, or the
	// board ran a flow from a branch that never reached upstream. update shows the diff
	// from the active tree and asks before it replaces it.
	return Plan{Action: Publish, FastForward: ff, From: f.Active.Tree, To: f.Up.Tree,
		Reason: "the active flow's commit " + Short(f.Active.Commit) + " is not in upstream's history (rewritten?): publishing replaces it"}
}

func refuse(why string) Plan { return Plan{Action: Refuse, Reason: why} }

// Short is the first 12 characters of a tree or commit id, as people read it.
func Short(id string) string { return id[:min(12, len(id))] }

// Package flowtest is the test support of package flow.
package flowtest

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"sync"

	"berimbau/internal/flow"
)

// Fake is an in-memory git checkout for tests: a commit graph shared with its
// clones, an upstream branch, and this checkout's HEAD. A commit's .berimbau/ holds
// only board.toml, and its tree id is the hash of that file.
type Fake struct {
	o     *origin
	head  string
	dirty bool
	calls []string
	fails map[string]error
	alone bool // no upstream
}

// Fail makes method (Fetch, Upstream, Commits or HeadOf) return err from now on; nil ends it.
func (f *Fake) Fail(method string, err error) {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	if f.fails == nil {
		f.fails = map[string]error{}
	}
	f.fails[method] = err
}

// DropUpstream leaves this checkout's branch with no upstream.
func (f *Fake) DropUpstream() {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.alone = true
}

// origin is what the clones of one repository share.
type origin struct {
	mu       sync.Mutex
	commits  map[string]fakeCommit
	upstream string
	n        int
}

type fakeCommit struct{ tree, parent, board string }

// NewFake is a repository with one commit whose board.toml is board, checked out
// and pushed.
func NewFake(board string) *Fake {
	o := &origin{commits: map[string]fakeCommit{}}
	c := o.commit("", board)
	o.upstream = c
	return &Fake{o: o, head: c}
}

// FakeTree is the tree id a Fake gives the .berimbau/ whose board.toml is board.
func FakeTree(board string) string { return hashOf("tree\x00" + board) }

func (o *origin) commit(parent, board string) string {
	o.n++
	id := hashOf(fmt.Sprintf("commit\x00%s\x00%s\x00%d", parent, board, o.n))
	o.commits[id] = fakeCommit{tree: FakeTree(board), parent: parent, board: board}
	return id
}

func hashOf(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Clone is another checkout of the same repository, at the upstream commit.
func (f *Fake) Clone() *Fake {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	return &Fake{o: f.o, head: f.o.upstream}
}

// Push adds a commit on top of the upstream whose board.toml is board, as another
// person's push would, and returns it.
func (f *Fake) Push(board string) string {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.o.upstream = f.o.commit(f.o.upstream, board)
	return f.o.upstream
}

// CommitLocal adds a commit on top of HEAD that the upstream does not have.
func (f *Fake) CommitLocal(board string) string {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.head = f.o.commit(f.head, board)
	return f.head
}

// Rewrite replaces the upstream's history with one new root commit whose board.toml is
// board, and resets this checkout to it, as a history rewrite and a reset --hard would.
func (f *Fake) Rewrite(board string) string {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.o.upstream = f.o.commit("", board)
	f.head = f.o.upstream
	return f.head
}

// ResetUpstream moves the upstream to commit, as a force push would.
func (f *Fake) ResetUpstream(commit string) {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.o.upstream = commit
}

func (f *Fake) SetDirty(dirty bool) {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	f.dirty = dirty
}

// Head is this checkout's HEAD commit.
func (f *Fake) Head() string {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	return f.head
}

// Calls are the Repo methods called so far, by name, in order.
func (f *Fake) Calls() []string {
	f.o.mu.Lock()
	defer f.o.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *Fake) call(name string) func() {
	f.o.mu.Lock()
	f.calls = append(f.calls, name)
	return f.o.mu.Unlock
}

func (f *Fake) Local(context.Context) (flow.Local, error) {
	defer f.call("Local")()
	l := flow.Local{Tree: f.o.commits[f.head].tree, Commit: f.head}
	if f.dirty {
		l.Problem = flow.Dirty
	}
	return l, nil
}

func (f *Fake) Fetch(context.Context) error {
	defer f.call("Fetch")()
	return f.fails["Fetch"]
}

func (f *Fake) Upstream(context.Context) (flow.Ref, error) {
	defer f.call("Upstream")()
	if err := f.fails["Upstream"]; err != nil {
		return flow.Ref{}, err
	}
	return flow.Ref{Commit: f.o.upstream, Tree: f.o.commits[f.o.upstream].tree}, nil
}

// HeadOf is this checkout's HEAD commit whatever dir is; CommitLocal moves it.
func (f *Fake) HeadOf(context.Context, string) (string, error) {
	defer f.call("HeadOf")()
	if err := f.fails["HeadOf"]; err != nil {
		return "", err
	}
	return f.head, nil
}

// UpstreamName is origin/main, "" after DropUpstream.
func (f *Fake) UpstreamName(context.Context) (string, error) {
	defer f.call("UpstreamName")()
	if f.alone {
		return "", nil
	}
	return "origin/main", nil
}

// Commits counts the commits from to back to from that change the tree of their parent.
func (f *Fake) Commits(_ context.Context, from, to string) (int, error) {
	defer f.call("Commits")()
	n := 0
	for c := to; c != "" && c != from; c = f.o.commits[c].parent {
		if f.o.commits[c].tree != f.o.commits[f.o.commits[c].parent].tree {
			n++
		}
	}
	return n, f.fails["Commits"]
}

func (f *Fake) Diff(_ context.Context, from, to string) (string, error) {
	defer f.call("Diff")()
	return fmt.Sprintf("diff %s..%s\n", flow.Short(from), flow.Short(to)), nil
}

func (f *Fake) IsAncestor(_ context.Context, a, b string) (bool, error) {
	defer f.call("IsAncestor")()
	return f.o.ancestor(a, b), nil
}

func (o *origin) ancestor(a, b string) bool {
	if _, ok := o.commits[a]; !ok {
		return false
	}
	for c := b; c != ""; c = o.commits[c].parent {
		if c == a {
			return true
		}
	}
	return false
}

func (f *Fake) FastForward(context.Context) error {
	defer f.call("FastForward")()
	if !f.o.ancestor(f.head, f.o.upstream) {
		return flow.ErrDiverged
	}
	f.head = f.o.upstream
	return nil
}

func (f *Fake) File(_ context.Context, tree, name string) ([]byte, error) {
	defer f.call("File")()
	for _, c := range f.o.commits {
		if c.tree == tree && name == "board.toml" {
			return []byte(c.board), nil
		}
	}
	return nil, fmt.Errorf("flow: no %s in tree %s", name, flow.Short(tree))
}

// Origin is a repository with no origin remote, on main.
func (f *Fake) Origin(context.Context) (flow.Origin, error) {
	defer f.call("Origin")()
	return flow.Origin{Base: "main"}, nil
}

var _ flow.Repo = (*Fake)(nil)

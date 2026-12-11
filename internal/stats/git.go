package stats

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/flow/gitrepo"
)

const (
	autoMergeGrep = "^auto-merged: two-way door"
	revertGrep    = "^This reverts commit [0-9a-f]\\{7,40\\}"
)

var (
	revertLine = regexp.MustCompile(`(?m)^This reverts commit ([0-9a-f]{7,40})`)
	prSubject  = regexp.MustCompile(`^Merge pull request #([0-9]+) from `)
)

// Reverts reads the git history of main in root: the auto-merges whose committer time
// is in w, and the reverts in w of an auto-merge or of a commit one brought in. An
// auto-merge is a merge commit with a message line starting "auto-merged: two-way door";
// a revert says "This reverts commit <sha>", unless the merge brought the revert in
// itself. The history is origin/main, else main, else HEAD, never ordered by date.
func Reverts(ctx context.Context, root string, w Window) (merges int, reverts []Revert, err error) {
	g := git{root: root}
	if _, err := g.run(ctx, "rev-parse", "--git-dir"); err != nil {
		return 0, nil, errors.New("not a git repository")
	}
	rev := ""
	for _, r := range []string{"origin/main", "main", "HEAD"} {
		if _, err := g.run(ctx, "rev-parse", "--verify", "--quiet", "--end-of-options", r+"^{commit}"); err == nil {
			rev = r
			break
		}
	}
	if rev == "" {
		return 0, nil, errors.New("no main branch")
	}
	if out, err := g.run(ctx, "rev-parse", "--is-shallow-repository"); err != nil {
		return 0, nil, err
	} else if strings.TrimSpace(out) != "false" {
		return 0, nil, errors.New("shallow clone: the history is cut (git fetch --unshallow)")
	}

	autos, err := g.commits(ctx, "--merges", "--grep="+autoMergeGrep, rev)
	if err != nil {
		return 0, nil, err
	}
	brought := map[string][]string{}
	for _, m := range autos {
		if t, err := g.when(ctx, m); err != nil {
			return 0, nil, err
		} else if inWindow(t, w) {
			merges++
		}
		if brought[m], err = g.commits(ctx, m+"^1.."+m); err != nil {
			return 0, nil, err
		}
	}
	candidates, err := g.commits(ctx, "--grep="+revertGrep, rev)
	if err != nil {
		return 0, nil, err
	}
	for _, r := range candidates {
		t, err := g.when(ctx, r)
		if err != nil {
			return 0, nil, err
		}
		if !inWindow(t, w) {
			continue
		}
		msg, err := g.run(ctx, "log", "--no-show-signature", "-1", "--format=%B", r)
		if err != nil {
			return 0, nil, err
		}
		var named []string
		for _, m := range revertLine.FindAllStringSubmatch(msg, -1) {
			named = append(named, m[1])
		}
		for _, m := range autos {
			// A branch that reverts its own commit before it merges reverts no auto-merge.
			if contains(brought[m], r) {
				continue
			}
			if !namesAny(brought[m], named) {
				continue
			}
			pr, err := g.prOf(ctx, m)
			if err != nil {
				return 0, nil, err
			}
			reverts = append(reverts, Revert{Commit: r, Of: m, PR: pr, Date: t})
		}
	}
	return merges, reverts, nil
}

func inWindow(t time.Time, w Window) bool { return !t.Before(w.From) && !t.After(w.To) }

func contains(shas []string, sha string) bool {
	for _, s := range shas {
		if s == sha {
			return true
		}
	}
	return false
}

// namesAny reports whether any of named is a sha, or a prefix of one, of shas.
func namesAny(shas, named []string) bool {
	for _, s := range shas {
		for _, n := range named {
			if strings.HasPrefix(s, n) {
				return true
			}
		}
	}
	return false
}

type git struct{ root string }

// run is git in the repository at root, through the one package that runs git.
func (g git) run(ctx context.Context, args ...string) (string, error) {
	return gitrepo.Run(ctx, g.root, args...)
}

// commits is the shas git rev-list gives for args, oldest first, never ordered by date.
func (g git) commits(ctx context.Context, args ...string) ([]string, error) {
	out, err := g.run(ctx, append([]string{"rev-list", "--reverse", "--topo-order", "--basic-regexp"}, args...)...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// when is the commit's committer time.
func (g git) when(ctx context.Context, sha string) (time.Time, error) {
	out, err := g.run(ctx, "log", "--no-show-signature", "-1", "--format=%ct", sha)
	if err != nil {
		return time.Time{}, err
	}
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(n, 0), nil
}

// prOf is the number in GitHub's merge subject as "#n", or "?".
func (g git) prOf(ctx context.Context, sha string) (string, error) {
	out, err := g.run(ctx, "log", "--no-show-signature", "-1", "--format=%s", sha)
	if err != nil {
		return "", err
	}
	if m := prSubject.FindStringSubmatch(strings.TrimSpace(out)); m != nil {
		return "#" + m[1], nil
	}
	return "?", nil
}

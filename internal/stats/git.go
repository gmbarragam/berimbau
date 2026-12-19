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

	autos, err := g.log(ctx, "--merges", "--grep="+autoMergeGrep, rev)
	if err != nil {
		return 0, nil, err
	}
	for _, m := range autos {
		if inWindow(m.when, w) {
			merges++
		}
	}
	candidates, err := g.log(ctx, "--grep="+revertGrep, rev)
	if err != nil {
		return 0, nil, err
	}
	// The commits each auto-merge brought in, read at the first revert in w: it is one
	// git call per auto-merge, and most windows have no revert.
	var brought map[string][]string
	for _, r := range candidates {
		if !inWindow(r.when, w) {
			continue
		}
		if brought == nil {
			brought = map[string][]string{}
			for _, m := range autos {
				if brought[m.sha], err = g.broughtBy(ctx, m.sha); err != nil {
					return 0, nil, err
				}
			}
		}
		msg, err := g.run(ctx, "log", "--no-show-signature", "-1", "--format=%B", r.sha)
		if err != nil {
			return 0, nil, err
		}
		var named []string
		for _, m := range revertLine.FindAllStringSubmatch(msg, -1) {
			named = append(named, m[1])
		}
		for _, m := range autos {
			// A branch that reverts its own commit before it merges reverts no auto-merge.
			if contains(brought[m.sha], r.sha) {
				continue
			}
			if !namesAny(brought[m.sha], named) {
				continue
			}
			reverts = append(reverts, Revert{Commit: r.sha, Of: m.sha, PR: prOf(m.subject), Date: r.when})
		}
	}
	return merges, reverts, nil
}

func inWindow(t time.Time, w Window) bool { return !t.Before(w.From) }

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

type commit struct {
	sha     string
	when    time.Time // committer time
	subject string
}

// log is the commits git log gives for args, oldest first, never ordered by date.
func (g git) log(ctx context.Context, args ...string) ([]commit, error) {
	out, err := g.run(ctx, append([]string{"log", "--no-show-signature", "--reverse", "--topo-order",
		"--basic-regexp", "--format=%H %ct %s"}, args...)...)
	if err != nil {
		return nil, err
	}
	var cs []commit
	for line := range strings.Lines(out) {
		sha, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		secs, subject, _ := strings.Cut(rest, " ")
		n, err := strconv.ParseInt(secs, 10, 64)
		if err != nil {
			return nil, err
		}
		cs = append(cs, commit{sha: sha, when: time.Unix(n, 0), subject: subject})
	}
	return cs, nil
}

// broughtBy is the shas the merge commit sha brought in, itself included.
func (g git) broughtBy(ctx context.Context, sha string) ([]string, error) {
	out, err := g.run(ctx, "rev-list", sha+"^1.."+sha)
	if err != nil {
		return nil, err
	}
	return strings.Fields(out), nil
}

// prOf is the number in GitHub's merge subject as "#n", or "?".
func prOf(subject string) string {
	if m := prSubject.FindStringSubmatch(subject); m != nil {
		return "#" + m[1]
	}
	return "?"
}

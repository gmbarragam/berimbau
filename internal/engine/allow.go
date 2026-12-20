package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
	"berimbau/internal/supervise"
)

// selfCgroup names this process's cgroup; a test points it at a file of its own.
var selfCgroup = "/proc/self/cgroup"

// Allow lets the card's agents edit the files paths under .berimbau/, until the card is
// done or cancelled. It refuses a caller inside a run of this board: a guard against an
// agent granting itself, not a sandbox. Paths already granted write no event.
func (e *Engine) Allow(ctx context.Context, ref string, paths []string) (state.Card, error) {
	if e.insideRun() {
		return state.Card{}, errors.New("allow is a person's command: it cannot run inside a run of this board")
	}
	if len(paths) == 0 {
		return state.Card{}, errors.New("name the files to allow")
	}
	for _, p := range paths {
		if err := event.AllowedPath(p); err != nil {
			return state.Card{}, err
		}
		switch info, err := os.Stat(filepath.Join(e.d.Root, filepath.FromSlash(p))); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return state.Card{}, err
		case info.IsDir():
			return state.Card{}, fmt.Errorf("%q is a directory: name each file", p)
		}
	}
	return e.change(ctx, ref, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		if c.Phase == state.Closed {
			return event.Event{}, fmt.Errorf("card %s is %s", c.ID, c.Status)
		}
		if err := e.mayDecide(c); err != nil {
			return event.Event{}, err
		}
		granted := c.AllowedPaths()
		fresh := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return slices.Contains(granted, p) })
		slices.Sort(fresh)
		if fresh = slices.Compact(fresh); len(fresh) == 0 {
			return event.Event{}, nil
		}
		return l.NewEvent(c.ID, c.Head, event.Allowed, c.Step, nil, event.AllowedData{Paths: fresh}, nil), nil
	})
}

// insideRun reports whether this process belongs to a run of this board: its
// BERIMBAU_RUN_DIR is under the board's runs directory, or its cgroup is the scope of
// one of the run or job directories there, which survives an unset variable. A linked
// work tree also answers for the main one, where the runs are.
func (e *Engine) insideRun() bool {
	roots := []string{e.d.Root}
	if main := mainWorkTree(e.d.Root); main != "" {
		roots = append(roots, main)
	}
	cgroup, _ := os.ReadFile(selfCgroup) // none off Linux
	for _, root := range roots {
		runs := runsDir(root)
		if dir := os.Getenv("BERIMBAU_RUN_DIR"); dir != "" {
			rel, err := filepath.Rel(realPath(runs), realPath(dir))
			if err == nil && rel != "." && filepath.IsLocal(rel) {
				return true
			}
		}
		if len(cgroup) == 0 {
			continue
		}
		// runs/<card>/<run> for an agent, runs/<card>/jobs/... below it for a check.
		for _, depth := range []string{"*/*", "*/*/*", "*/*/*/*"} {
			dirs, _ := filepath.Glob(filepath.Join(runs, depth))
			for _, d := range dirs {
				if supervise.InScopeOf(string(cgroup), d) {
					return true
				}
			}
		}
	}
	return false
}

// mainWorkTree is the main work tree of the linked one at root, or "".
func mainWorkTree(root string) string {
	b, err := os.ReadFile(filepath.Join(root, ".git"))
	if err != nil {
		return ""
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	if !ok {
		return ""
	}
	main, _, ok := strings.Cut(gitdir, "/.git/worktrees/")
	if !ok {
		return ""
	}
	return main
}

// realPath is p with its links followed, or p cleaned when it cannot be.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

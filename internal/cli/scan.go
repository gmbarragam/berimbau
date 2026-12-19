package cli

// `boards scan` finds the repositories under a directory and says which have a registered
// board, which a board this machine does not know and which none; `-i` asks what to do
// with each. `boards add` registers one project without init.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"berimbau/internal/boards"
	"berimbau/internal/flow"
	"berimbau/internal/machine"
)

// scanResult is what `boards scan --json` prints: no list is null, each is sorted by path.
type scanResult struct {
	Root         string             `json:"root"`
	Depth        int                `json:"depth"`
	Registered   []scanRegistered   `json:"registered"`
	Unregistered []scanUnregistered `json:"unregistered"`
	NoBoard      []scanNoBoard      `json:"no_board"`
}

type scanRegistered struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"` // active, paused or missing
}

type scanUnregistered struct {
	Path string `json:"path"`
}

type scanNoBoard struct {
	Path        string `json:"path"`
	Uncommitted bool   `json:"uncommitted"` // board.toml is on disk and not committed
}

// scanSpec is what `boards scan` takes: its flags are refused on every other boards form.
var scanSpec = command{max: 1, flags: "interactive depth"}

// scanCmd is `boards scan`. It opens no engine and no store, and without -i writes nothing.
func scanCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("boards", scanSpec, args)
	switch {
	case err != nil:
	case a.depth < 0:
		err = errors.New("--depth cannot be negative")
	case a.interactive && a.json:
		err = errors.New("scan -i has no --json")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau boards: %v\n%s\n", err, boardsUsage)
		return exitInvalid
	}
	if a.interactive {
		switch {
		case os.Getenv("BERIMBAU_CONTRACT") != "":
			err = errors.New("people commands cannot run inside an agent or a check")
		case !isTerminal(stdin) || !isTerminal(stdout):
			err = errors.New("scan -i needs a terminal on stdin and stdout; run `berimbau boards scan` for the list")
		}
		if err != nil {
			return exitCode(stderr, "boards", err)
		}
	}
	dir := "."
	if len(a.pos) > 0 {
		dir = a.pos[0]
	}
	res, err := scan(ctx, dir, a.depth, stderr, newRepo)
	if err != nil {
		return exitCode(stderr, "boards", err)
	}
	if a.json {
		return exitCode(stderr, "boards", render(stdout, res, true))
	}
	if err := printScan(stdout, res); err != nil {
		return exitCode(stderr, "boards", err)
	}
	if !a.interactive {
		return exitOK
	}
	return pickBoards(ctx, res, newGuide(stdin, stdout), stderr, newRepo)
}

// scan groups the repositories under dir, at most depth directories down.
func scan(ctx context.Context, dir string, depth int, stderr io.Writer, newRepo NewRepo) (scanResult, error) {
	res := scanResult{Depth: depth, Registered: []scanRegistered{}, Unregistered: []scanUnregistered{}, NoBoard: []scanNoBoard{}}
	res.Root = boards.Real(dir)
	switch info, err := os.Stat(res.Root); {
	case err != nil:
		return res, err
	case !info.IsDir():
		return res, fmt.Errorf("%s is not a directory", res.Root)
	}
	reg, err := boards.LoadDefault()
	if err != nil {
		return res, err
	}
	trees, err := treeDirs()
	if err != nil {
		return res, err
	}
	repos := findRepos(res.Root, depth, trees, stderr)

	// A board belongs to the deepest repository that holds it.
	holds := map[string]bool{}
	for _, b := range reg.Boards {
		owner := ""
		for _, r := range repos {
			if inDir(b.Path, r) && len(r) > len(owner) {
				owner = r
			}
		}
		if owner != "" {
			holds[owner] = true
			res.Registered = append(res.Registered, scanRegistered{Name: reg.Name(b), Path: b.Path, State: boardState(b)})
		}
	}
	for _, r := range repos {
		if holds[r] {
			continue
		}
		const boardFile = ".berimbau/board.toml"
		repo := newRepo(r)
		_, err := repo.File(ctx, "HEAD", boardFile)
		if err == nil {
			res.Unregistered = append(res.Unregistered, scanUnregistered{Path: r})
			continue
		}
		// No HEAD or no file at it is an ordinary "no board"; a git that cannot read the
		// repository (dubious ownership, a broken .git) is said.
		if l, lerr := repo.Local(ctx); lerr != nil || l.Problem == flow.NotGit {
			fmt.Fprintf(stderr, "berimbau boards: warning: %s: %v\n", r, err)
		}
		_, err = os.Stat(filepath.Join(r, boardFile))
		res.NoBoard = append(res.NoBoard, scanNoBoard{Path: r, Uncommitted: err == nil})
	}
	slices.SortFunc(res.Registered, func(a, b scanRegistered) int { return strings.Compare(a.Path, b.Path) })
	return res, nil
}

// treeDirs are the directories of berimbau's worktrees, by real path.
func treeDirs() ([]string, error) {
	state, err := machine.StateDir()
	if err != nil {
		return nil, err
	}
	dirs := []string{boards.Real(filepath.Join(state, "trees"))}
	if t := os.Getenv("BERIMBAU_TREES"); t != "" {
		dirs = append(dirs, boards.Real(t))
	}
	return dirs, nil
}

// inDir reports whether path is dir or lies inside it; both are clean.
func inDir(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
}

// skippedName is a directory name the walk never enters.
func skippedName(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor"
}

// leadsIntoSkipped reports whether a link's target is, or is inside, a directory the walk
// never enters. Inside root every name below it counts; outside it, the target's own.
func leadsIntoSkipped(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(rel) {
		return skippedName(filepath.Base(target))
	}
	return rel != "." && slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), skippedName)
}

// findRepos walks root breadth first and returns, sorted, the real paths of the
// directories with a .git entry. Each real path is visited once, so a link loop ends.
func findRepos(root string, depth int, trees []string, stderr io.Writer) []string {
	var repos []string
	seen := map[string]bool{root: true}
	level := []string{root}
	for d := 0; len(level) > 0; d++ {
		var next []string
		for _, dir := range level {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
				repos = append(repos, dir)
			}
			if d >= depth {
				continue
			}
			// ReadDir returns what it read before an error.
			entries, err := os.ReadDir(dir)
			if err != nil {
				fmt.Fprintf(stderr, "berimbau boards: warning: %v\n", err)
			}
			for _, e := range entries {
				name := e.Name()
				if skippedName(name) || e.Type()&(os.ModeDir|os.ModeSymlink) == 0 {
					continue
				}
				child := boards.Real(filepath.Join(dir, name))
				if seen[child] || slices.ContainsFunc(trees, func(t string) bool { return inDir(child, t) }) ||
					(e.Type()&os.ModeSymlink != 0 && leadsIntoSkipped(root, child)) {
					continue
				}
				seen[child] = true
				if info, err := os.Stat(child); err == nil && info.IsDir() {
					next = append(next, child)
				}
			}
		}
		level = next
	}
	slices.Sort(repos)
	return repos
}

// printScan is the three groups, each under its heading, in padded columns.
func printScan(w io.Writer, res scanResult) error {
	var b strings.Builder
	group := func(heading string, rows [][]string) {
		b.WriteString(heading + ":\n")
		if len(rows) == 0 {
			b.WriteString("  none\n")
		}
		var widths [3]int
		for _, row := range rows {
			for c, cell := range row {
				widths[c] = max(widths[c], utf8.RuneCountInString(cell))
			}
		}
		for _, row := range rows {
			for c, cell := range row {
				if c < len(row)-1 {
					cell = pad(cell, widths[c])
				}
				b.WriteString("  " + cell)
			}
			b.WriteByte('\n')
		}
	}
	var registered, unregistered, noBoard [][]string
	for _, r := range res.Registered {
		registered = append(registered, []string{clipLine(r.Name, maxAgentLine), r.Path, r.State})
	}
	for _, r := range res.Unregistered {
		unregistered = append(unregistered, []string{r.Path})
	}
	for _, r := range res.NoBoard {
		row := []string{r.Path}
		if r.Uncommitted {
			row = append(row, "board.toml not committed")
		}
		noBoard = append(noBoard, row)
	}
	group("registered", registered)
	group("unregistered", unregistered)
	group("no board", noBoard)
	_, err := io.WriteString(w, b.String())
	return err
}

// pickBoards asks what to do with each repository that has no registered board. A pick
// that fails is said and the next is still asked; the end of the input stops.
func pickBoards(ctx context.Context, res scanResult, g guide, stderr io.Writer, newRepo NewRepo) int {
	code := exitOK
	// failed reports err and whether to stop.
	failed := func(path string, err error) (stop bool) {
		if err != nil {
			code = exitCode(stderr, "boards", fmt.Errorf("%s: %w", path, err))
		}
		return errors.Is(err, errNoAnswer)
	}
	for _, r := range res.Unregistered {
		// The path has a line of its own: a list cuts its question at the terminal's width.
		fmt.Fprintf(g.out, "\n%s has a board:\n", r.Path)
		pick, err := g.choose("Register it", "skip", "skip is the default: nothing changes", []option{
			{"run", "run", "register it"},
			{"paused", "paused", "register it paused"},
			{"skip", "skip", "leave it"},
		})
		// addBoard walks up: without this check a repository whose .berimbau/ is gone from
		// disk would register a project above it.
		if err == nil && pick != "skip" && !hasBoard(r.Path) {
			err = errors.New("its .berimbau/ is not on disk: restore it, then run scan again")
		}
		if err == nil && pick != "skip" {
			var name string
			var added bool
			if name, _, added, err = addBoard(r.Path, pick == "paused"); err == nil {
				fmt.Fprintln(g.out, addedLine(name, added))
			}
		}
		if failed(r.Path, err) {
			return code
		}
	}
	for _, r := range res.NoBoard {
		if r.Uncommitted {
			fmt.Fprintf(g.out, "\n%s has a board.toml that is not committed: commit it, then: berimbau boards add %s\n", r.Path, shQuote(r.Path))
			continue
		}
		fmt.Fprintf(g.out, "\n%s has no board:\n", r.Path)
		pick, err := g.choose("Set it up", "skip", "skip is the default: nothing changes", []option{
			{"setup", "setup", "the guided init"},
			{"skip", "skip", "leave it"},
		})
		if err == nil && pick == "setup" {
			err = setUp(ctx, r.Path, g, newRepo)
		}
		if failed(r.Path, err) {
			return code
		}
	}
	return code
}

// setUp runs the guided init in dir. It changes into it, as the guide's update and trial
// card find the project from the working directory, and changes back.
func setUp(ctx context.Context, dir string, g guide, newRepo NewRepo) (err error) {
	o, err := initArgs(nil)
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Chdir(wd)) }()
	return initGuide(ctx, dir, o, g, newRepo)
}

// addBoard registers the project at or above path, paused when asked, in one write of
// boards.toml. An entry that is there is left as it is (added is false).
func addBoard(path string, paused bool) (name, root string, added bool, err error) {
	root, err = findProject(boards.Real(path))
	if err != nil {
		return "", "", false, fmt.Errorf("%w: berimbau init sets a project up", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".berimbau", "board.toml")); err != nil {
		return "", "", false, fmt.Errorf("%s has no board (%w): berimbau init sets a project up", root, err)
	}
	file, err := boards.DefaultPath()
	if err != nil {
		return "", "", false, err
	}
	reg, err := boards.Load(file)
	if err != nil {
		return "", "", false, err
	}
	if added, err = reg.Add(root); err != nil {
		return "", "", false, err
	}
	if added {
		if paused {
			reg.SetPaused(root, true)
		}
		if err := reg.Save(); err != nil {
			return "", "", false, err
		}
		_ = machine.Wake() // a sleeping serve sees the board now
	}
	return reg.Name(boards.Board{Path: root}), root, added, nil
}

func addedLine(name string, added bool) string {
	if added {
		return "registered " + name
	}
	return "already registered " + name
}

// boardsAdd is `boards add`.
func boardsAdd(w io.Writer, path string, asJSON bool) error {
	name, root, added, err := addBoard(path, false)
	if err != nil {
		return err
	}
	if asJSON {
		return render(w, map[string]any{"name": name, "path": root, "added": added}, true)
	}
	_, err = fmt.Fprintln(w, addedLine(name, added))
	return err
}

// boardState is the state of a registered board, as boards and boards scan name it.
func boardState(b boards.Board) string {
	switch {
	case !hasBoard(b.Path):
		return "missing"
	case b.Paused:
		return "paused"
	}
	return "active"
}

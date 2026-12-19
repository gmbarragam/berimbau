package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/flow/gitrepo"
	"berimbau/internal/machine"
	"berimbau/internal/state"
	"berimbau/internal/systemd"
)

const uninstallUsage = "usage: berimbau uninstall [--yes]"

// executablePath and askable are replaced by tests: the running binary's path, and
// whether a stream is a terminal.
var (
	executablePath = os.Executable
	askable        = isTerminal
)

// uninstallPlan is everything uninstall will look at, built before anything is removed.
type uninstallPlan struct {
	Unit       string // path of berimbau.service ("" when systemd has none here, e.g. darwin)
	UnitThere  bool
	StateDir   string
	StateThere bool
	Binary     string // os.Executable() with symlinks resolved
	BinaryHow  string // "delete" | "package"
	PackageCmd string // the package manager's command when BinaryHow == "package"
	ConfigDir  string // kept
	Boards     []boards.Board
	Blocks     []string // one line per refusal, each says how to finish or save it
}

// uninstallCmd is `uninstall [--yes]`.
func uninstallCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("uninstall", ownSpecs["uninstall"], args)
	if err == nil && a.json {
		err = errors.New("--json is not accepted: uninstall prints text")
	}
	if err != nil {
		fmt.Fprintf(stderr, "berimbau uninstall: %v\n%s\n", err, uninstallUsage)
		return exitInvalid
	}
	if os.Getenv("BERIMBAU_CONTRACT") != "" {
		return exitCode(stderr, "uninstall", errors.New("people commands cannot run inside an agent or a check"))
	}
	p, err := planUninstall(ctx, newRepo)
	if err != nil {
		return exitCode(stderr, "uninstall", err)
	}
	p.print(stdout)
	if len(p.Blocks) > 0 {
		fmt.Fprintln(stderr, "berimbau uninstall: refused, nothing removed:")
		for _, b := range p.Blocks {
			fmt.Fprintln(stderr, "  "+b)
		}
		return exitInvalid
	}
	if !a.yes {
		if !askable(stdin) || !askable(stdout) {
			fmt.Fprintln(stderr, "berimbau uninstall: uninstall removes files: confirm it from a terminal, or pass --yes")
			return exitInvalid
		}
		fmt.Fprint(stdout, "remove these? [y/N] ")
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		if answer := strings.ToLower(strings.TrimSpace(line)); answer != "y" && answer != "yes" {
			fmt.Fprintln(stdout, "nothing removed")
			return exitInvalid
		}
	}
	return exitCode(stderr, "uninstall", p.remove(ctx, stdout))
}

func planUninstall(ctx context.Context, newRepo NewRepo) (uninstallPlan, error) {
	var p uninstallPlan
	if goos != "darwin" {
		unit, err := systemd.UnitPath(systemd.UnitName)
		if err != nil {
			return p, err
		}
		p.Unit = unit
		if p.UnitThere, err = systemd.Installed(systemd.UnitName); err != nil {
			return p, err
		}
	}
	var err error
	if p.StateDir, err = machine.StateDir(); err != nil {
		return p, err
	}
	if _, err := os.Stat(p.StateDir); err == nil {
		p.StateThere = true
	}
	exe, err := executablePath()
	if err == nil {
		var real string
		if real, err = filepath.EvalSymlinks(exe); err == nil {
			exe = real
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err != nil {
		return p, err
	}
	p.Binary, p.BinaryHow = exe, "delete"
	if home, err := os.UserHomeDir(); err != nil || !within(home, exe) {
		p.BinaryHow, p.PackageCmd = "package", packageCommand(ctx, exe)
	}
	cfg, err := config.DefaultPath()
	if err != nil {
		return p, err
	}
	p.ConfigDir = filepath.Dir(cfg)
	reg, err := boards.LoadDefault()
	if err != nil {
		return p, err
	}
	p.Boards = reg.Boards
	p.Blocks = append(runningBlocks(ctx, p.Boards, newRepo), worktreeBlocks(ctx, p.StateDir)...)
	return p, nil
}

// within reports whether path is under dir.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// packageCommand is how the package manager that owns exe removes it.
func packageCommand(ctx context.Context, exe string) string {
	if strings.Contains(exe, "/Cellar/berimbau/") { // where every Homebrew keeps a formula's files
		return "brew services stop berimbau; brew uninstall berimbau"
	}
	if _, err := exec.LookPath("dpkg"); err == nil && exec.CommandContext(ctx, "dpkg", "-S", exe).Run() == nil {
		return "sudo apt remove berimbau"
	}
	if _, err := exec.LookPath("rpm"); err == nil && exec.CommandContext(ctx, "rpm", "-qf", exe).Run() == nil {
		return "sudo dnf remove berimbau"
	}
	return "remove it with your package manager"
}

// runningBlocks is one line per running card on a registered board, and per board
// that cannot be read.
func runningBlocks(ctx context.Context, list []boards.Board, newRepo NewRepo) []string {
	var blocks []string
	for _, b := range list {
		if !hasBoard(b.Path) {
			continue
		}
		e, err := openChecked(b.Path, b.Config, newRepo, false)
		if err == nil {
			ov, oerr := e.Overview(ctx, false)
			if oerr != nil {
				err = oerr
			} else {
				for _, v := range ov.Cards {
					if v.Card.Status == state.Running {
						blocks = append(blocks, fmt.Sprintf("card %s is running on %s: wait for it, or run berimbau stop %s",
							short8(v.Card.ID), b.Path, short8(v.Card.ID)))
					}
				}
			}
		}
		if err != nil {
			blocks = append(blocks, fmt.Sprintf("board %s: %v: cannot tell whether a card runs; fix it or remove it from boards.toml", b.Path, err))
		}
	}
	return blocks
}

// worktreeBlocks is one line per card worktree under <state>/trees whose work is not
// saved. A missing state directory has none.
func worktreeBlocks(ctx context.Context, stateDir string) []string {
	dirs, _ := filepath.Glob(filepath.Join(stateDir, "trees", "*", "*"))
	slices.Sort(dirs)
	var blocks []string
	for _, dir := range dirs {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		blocks = append(blocks, worktreeBlock(ctx, dir)...)
	}
	return blocks
}

func worktreeBlock(ctx context.Context, dir string) []string {
	fail := func(err error) []string { return []string{fmt.Sprintf("%s: %v", dir, err)} }
	dirty, err := gitrepo.Run(ctx, dir, "status", "--porcelain")
	if err != nil {
		return fail(err)
	}
	if dirty != "" {
		return []string{fmt.Sprintf("%s: uncommitted changes: commit them and push the branch, or discard with git -C %s checkout . && git -C %s clean -fd", dir, dir, dir)}
	}
	branch, err := gitrepo.Run(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return fail(err)
	}
	var log string
	if _, uerr := gitrepo.Run(ctx, dir, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); uerr == nil {
		log, err = gitrepo.Run(ctx, dir, "log", "--oneline", "@{u}..")
	} else {
		base := "main"
		if _, merr := gitrepo.Run(ctx, dir, "rev-parse", "--verify", "--quiet", "main"); merr != nil {
			base = "origin/main"
		}
		log, err = gitrepo.Run(ctx, dir, "log", "--oneline", base+"..HEAD")
	}
	if err != nil {
		return fail(err)
	}
	if log == "" {
		return nil
	}
	n := len(strings.Split(log, "\n"))
	return []string{fmt.Sprintf("%s: %d commits no remote has: git -C %s push -u origin %s", dir, n, dir, branch)}
}

// print is the listing of what goes and what stays.
func (p uninstallPlan) print(w io.Writer) {
	gone := func(there bool) string {
		if there {
			return ""
		}
		return " (already gone)"
	}
	fmt.Fprintln(w, "will remove:")
	if p.Unit != "" {
		fmt.Fprintf(w, "  service unit: %s%s\n", p.Unit, gone(p.UnitThere))
	} else {
		fmt.Fprintln(w, "  service unit: none here (already gone)")
	}
	fmt.Fprintf(w, "  machine state: %s%s\n", p.StateDir, gone(p.StateThere))
	_, statErr := os.Stat(p.Binary)
	if p.BinaryHow == "package" {
		fmt.Fprintf(w, "  binary: %s not deleted: installed by a package manager; run: %s\n", p.Binary, p.PackageCmd)
	} else {
		fmt.Fprintf(w, "  binary: %s%s\n", p.Binary, gone(statErr == nil))
	}
	fmt.Fprintln(w, "keeps:")
	fmt.Fprintf(w, "  config: %s (identity, store config, key files); delete it by hand: rm -rf %s\n", p.ConfigDir, p.ConfigDir)
	fmt.Fprintln(w, "  every project's .berimbau/ (to remove one project, berimbau boards remove and the README, Remove one project from berimbau)")
	for _, b := range p.Boards {
		fmt.Fprintf(w, "  board in boards.toml: %s\n", b.Path)
	}
}

// remove does the work, in order, and stops at the first failure.
func (p uninstallPlan) remove(ctx context.Context, w io.Writer) error {
	var done []string
	fail := func(what string, err error) error {
		if len(done) == 0 {
			return fmt.Errorf("%s: %w; nothing was removed", what, err)
		}
		return fmt.Errorf("%s: %w; already removed: %s", what, err, strings.Join(done, ", "))
	}
	if p.Unit != "" {
		if p.UnitThere {
			if err := serviceUninstall(ctx, io.Discard); err != nil {
				return fail("service unit", err)
			}
			fmt.Fprintf(w, "removed service unit %s\n", p.Unit)
			done = append(done, "service unit")
		} else {
			fmt.Fprintf(w, "already gone service unit %s\n", p.Unit)
		}
	}
	if p.StateThere {
		if err := os.RemoveAll(p.StateDir); err != nil {
			return fail("machine state", err)
		}
		fmt.Fprintf(w, "removed machine state %s\n", p.StateDir)
		done = append(done, "machine state")
	} else {
		fmt.Fprintf(w, "already gone machine state %s\n", p.StateDir)
	}
	switch {
	case p.BinaryHow == "package":
		fmt.Fprintf(w, "kept binary %s: run: %s\n", p.Binary, p.PackageCmd)
	default:
		err := os.Remove(p.Binary)
		switch {
		case errors.Is(err, os.ErrNotExist):
			fmt.Fprintf(w, "already gone binary %s\n", p.Binary)
		case err != nil:
			return fail("binary", err)
		default:
			fmt.Fprintf(w, "removed binary %s\n", p.Binary)
		}
	}
	return nil
}

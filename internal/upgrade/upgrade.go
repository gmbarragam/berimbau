// Package upgrade replaces the installed berimbau binary from one of two sources:
// a build of a clean, up-to-date main checkout, or the latest release binary,
// checked against its sha256. Either way the new binary is written next to the
// installed one and renamed over it, so a process running the old image keeps
// running it.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"berimbau/internal/atomicfile"
	"berimbau/internal/flow/gitrepo"
)

// Source is the checkout an upgrade builds from.
type Source struct{ Checkout string }

// Options says what to upgrade, and from where.
type Options struct {
	From       string    // the checkout; empty: the one RecordPath names
	Installed  string    // path of the running binary, replaced on success
	RecordPath string    // file that holds the first checkout used
	Out        io.Writer // progress lines; nil discards them
	ReleaseURL string    // directory serving the release archive and checksums.txt; empty: the latest GitHub release
	Current    string    // the running binary's version line, to detect "already current"
}

// Result is what an upgrade installed.
type Result struct {
	Version, Commit, Installed, Checkout string
	Current                              bool // a release upgrade found the running version and changed nothing
}

// versionRE is what a build may be called: see engine.Version.
var versionRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+-g[0-9a-f]+)?$`)

// describe names the version of dir's HEAD, as `make build` does: the release tag on
// it, or the last release tag, the commits since and the commit. A release tag is
// vX.Y.Z; a tag with a suffix is none.
func describe(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "describe", "--tags", "--abbrev=12", "--match", "v[0-9]*", "--exclude", "*-*", "HEAD")
	if err != nil {
		return "", fmt.Errorf("cannot tell the version of %s: it needs a release tag vX.Y.Z in its history (git -C %s fetch --tags): %w", dir, dir, err)
	}
	version := strings.TrimPrefix(strings.TrimSpace(out), "v")
	if !versionRE.MatchString(version) {
		return "", fmt.Errorf("version %q of %s is not MAJOR.MINOR.PATCH or MAJOR.MINOR.PATCH-N-gCOMMIT: is its release tag vX.Y.Z?", version, dir)
	}
	return version, nil
}

// Run builds the checkout and replaces Installed with the result. On any failure the
// installed binary is untouched and no temporary file is left.
func Run(ctx context.Context, opts Options) (res Result, err error) {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	if err := replaceable(opts.Installed); err != nil {
		return res, err
	}
	src, err := resolve(opts)
	if errors.Is(err, errNoCheckout) {
		return fromRelease(ctx, opts, out)
	}
	if err != nil {
		return res, err
	}
	dir := src.Checkout
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !regexp.MustCompile(`(?m)^module berimbau\s*$`).Match(mod) {
		return res, fmt.Errorf("%s is not a berimbau checkout: no go.mod with `module berimbau`", dir)
	}

	status, err := git(ctx, dir, "status", "--porcelain")
	if err != nil {
		return res, err
	}
	if strings.TrimSpace(status) != "" {
		return res, fmt.Errorf("checkout has local changes: commit or remove them in %s", dir)
	}
	branch, err := git(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return res, err
	}
	if b := strings.TrimSpace(branch); b != "main" {
		return res, fmt.Errorf("checkout is on branch %q: upgrade builds main", b)
	}
	remotes, err := git(ctx, dir, "remote")
	if err != nil {
		return res, err
	}
	if strings.Contains("\n"+remotes+"\n", "\norigin\n") {
		fmt.Fprintln(out, "pulling main from origin")
		if _, err := git(ctx, dir, "pull", "--ff-only"); err != nil {
			return res, err
		}
	} else {
		fmt.Fprintln(out, "no remote named origin: building the checkout as it is")
	}
	sha, err := git(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return res, err
	}
	commit := strings.TrimSpace(sha)
	// Described after the pull: it is the pulled main's.
	version, err := describe(ctx, dir)
	if err != nil {
		return res, err
	}

	tmp := filepath.Join(filepath.Dir(opts.Installed), fmt.Sprintf(".berimbau-upgrade-%d", os.Getpid()))
	defer func() {
		if err != nil {
			os.Remove(tmp)
		}
	}()
	ldflags := fmt.Sprintf("-X berimbau/internal/engine.Version=%s -X berimbau/internal/engine.Commit=%s", version, commit)
	fmt.Fprintf(out, "building %s (commit %s)\n", version, commit)
	build := exec.CommandContext(ctx, "go", "build", "-ldflags", ldflags, "-o", tmp, "./cmd/berimbau")
	build.Dir = dir
	if msg, berr := build.CombinedOutput(); berr != nil {
		return res, fmt.Errorf("go build: %w\n%s", berr, msg)
	}
	got, err := exec.CommandContext(ctx, tmp, "version").Output()
	if err != nil {
		return res, fmt.Errorf("the new build does not run: %w", err)
	}
	if line := strings.TrimSpace(string(got)); !strings.Contains(line, version) || !strings.Contains(line, commit) {
		return res, fmt.Errorf("the new build says %q, not version %s commit %s", line, version, commit)
	}
	if err = atomicfile.Replace(tmp, opts.Installed); err != nil {
		return res, err
	}
	res = Result{Version: version, Commit: commit, Installed: opts.Installed, Checkout: dir}
	if err := record(opts.RecordPath, dir); err != nil {
		fmt.Fprintf(out, "warning: the checkout is not recorded: %v\n", err)
	}
	return res, nil
}

var errNoCheckout = errors.New("no checkout recorded")

// resolve finds the checkout: From, else the recorded one.
func resolve(opts Options) (Source, error) {
	from := opts.From
	if from == "" {
		raw, err := os.ReadFile(opts.RecordPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Source{}, err
		}
		from = strings.TrimSpace(string(raw))
	}
	if from == "" {
		return Source{}, errNoCheckout
	}
	abs, err := filepath.Abs(from)
	if err != nil {
		return Source{}, err
	}
	return Source{Checkout: abs}, nil
}

// record writes the checkout to path unless one is recorded already.
func record(path, checkout string) error {
	if path == "" {
		return nil
	}
	if raw, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(raw)) != "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfile.Write(path, []byte(checkout+"\n"), 0o644)
}

// git runs git in dir; gitrepo is the only package that runs it.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitrepo.Run(ctx, dir, args...)
}

// packageManaged are the directories a package manager owns: a binary there is
// upgraded by that manager, or the next package update undoes or breaks the swap.
var packageManaged = []string{
	"/usr/bin/", "/usr/sbin/", "/bin/", "/sbin/",
	"/opt/homebrew/", "/usr/local/Cellar/", "/home/linuxbrew/.linuxbrew/",
	"/nix/store/",
}

// replaceable says why the binary at installed cannot be swapped in place, before
// anything is downloaded or built.
func replaceable(installed string) error {
	for _, dir := range packageManaged {
		if strings.HasPrefix(installed, dir) {
			return fmt.Errorf("%s belongs to a package manager: upgrade it with that manager (apt, dnf, brew...)", installed)
		}
	}
	probe, err := os.CreateTemp(filepath.Dir(installed), ".berimbau-upgrade-probe-*")
	if err != nil {
		return fmt.Errorf("cannot write next to %s: install berimbau in a directory you own (install.sh uses ~/.local/bin)", installed)
	}
	probe.Close()
	return os.Remove(probe.Name())
}

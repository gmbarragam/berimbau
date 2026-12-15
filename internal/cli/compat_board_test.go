package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

const compatRoot = cli.CompatRoot

// compatHashes is compatHashOf the folder of each published version, one entry per version with
// a v<X.Y.Z> tag that has a folder. The owner adds a version's entry right after its tag: the
// folder of an unpublished version is not hashed.
var compatHashes = map[string]string{
	"v0.2.0": "88e4efdefa55f3a64dd1abd66e89eb7be6044c34c942f93f2370961edefc76bd",
}

// compatTags lists the release tags of the repository; a variable so a test can inject them.
var compatTags = func() ([]string, error) {
	out, err := gitrepo.Run(context.Background(), compatRoot, "tag", "--list", "v[0-9]*")
	return strings.Fields(out), err
}

var compatDirs = cli.CompatDirs

// readCompatCommit is the commit the folder's update recorded as the active flow, from its commit file.
func readCompatCommit(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "commit"))
	if err != nil {
		return "", fmt.Errorf("%s has no commit file: scripts/freeze-release writes it (%v)", dir, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// compatHashOf is one SHA-256 over every file under dir: path, executable bit and content.
func compatHashOf(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	// WalkDir visits in lexical order, so the paths come sorted.
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%q %t %d\n", filepath.ToSlash(rel), info.Mode()&0o111 != 0, len(data))
		h.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// frozenProblems is what is wrong with the folders under root: a folder of a published version
// (a name in tags) needs its hash in hashes, and it must match. A folder of an unpublished
// version is not looked at.
func frozenProblems(t *testing.T, root string, tags []string, hashes map[string]string) (problems []string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || !slices.Contains(tags, e.Name()) {
			continue
		}
		want, ok := hashes[e.Name()]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s is published (tag %s) and has no entry in compatHashes: add %q", e.Name(), e.Name(), compatHashOf(t, filepath.Join(root, e.Name()))))
		} else if got := compatHashOf(t, filepath.Join(root, e.Name())); got != want {
			problems = append(problems, fmt.Sprintf("%s changed: hash %s, want %s\nthe folder of a published version is what it wrote and is never edited", e.Name(), got, want))
		}
	}
	return problems
}

func TestCompatFixtureIsFrozen(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	tags, err := compatTags()
	if err != nil || len(tags) == 0 {
		t.Skipf("no release tags to tell the published versions by (a shallow clone?): %v", err)
	}
	for _, p := range frozenProblems(t, compatRoot, tags, compatHashes) {
		t.Error(p)
	}
}

func TestCompatFrozenCheck(t *testing.T) {
	root := t.TempDir()
	for _, v := range []string{"v1.0.0", "v2.0.0"} {
		write(t, filepath.Join(root, v, "cli.txt"), "init\n", 0o644)
	}
	hash := compatHashOf(t, filepath.Join(root, "v1.0.0"))
	tags := []string{"v0.9.0", "v1.0.0"} // v2.0.0 has a folder and no tag
	if got := frozenProblems(t, root, tags, map[string]string{"v1.0.0": hash}); len(got) > 0 {
		t.Errorf("a published folder with its hash, and an unpublished one: %q", got)
	}
	write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "init \n", 0o644) // one byte
	if got := frozenProblems(t, root, tags, map[string]string{"v1.0.0": hash}); len(got) != 1 || !strings.Contains(got[0], "v1.0.0 changed") {
		t.Errorf("a changed byte: %q", got)
	}
	if got := frozenProblems(t, root, tags, nil); len(got) != 1 || !strings.Contains(got[0], "no entry in compatHashes") {
		t.Errorf("a published folder without a hash: %q", got)
	}
}

// TestCompatFoldersAreAllRun: the board and surface tests run one subtest per folder, so a new
// folder is tested without a line of code.
func TestCompatFoldersAreAllRun(t *testing.T) {
	dirs := compatDirs(t)
	if !slices.Contains(dirs, "v0.2.0") {
		t.Errorf("compat folders %q: v0.2.0 is missing", dirs)
	}
	for _, name := range dirs {
		if _, err := os.Stat(filepath.Join(compatRoot, name, "cli.txt")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCompatCommitFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := readCompatCommit(dir); err == nil || !strings.Contains(err.Error(), "has no commit file") {
		t.Errorf("a folder without a commit file: %v", err)
	}
	write(t, filepath.Join(dir, "commit"), "abc123\n", 0o644)
	if got, err := readCompatCommit(dir); err != nil || got != "abc123" {
		t.Errorf("commit = %q, %v", got, err)
	}
}

// compatCopy copies one directory of the fixture, keeping each file's executable bit.
func compatCopy(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if info.Mode()&0o111 != 0 {
			mode = 0o755
		}
		write(t, filepath.Join(to, rel), string(data), mode)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type compatCard struct {
	ID, Title, Step, Status string
	Hold                    *hold
}

// TestCompatBoardRuns runs this build on a copy of the board of each version, one subtest per
// folder of compatRoot.
func TestCompatBoardRuns(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	for _, name := range compatDirs(t) {
		t.Run(name, func(t *testing.T) { compatBoardRuns(t, filepath.Join(compatRoot, name), name) })
	}
}

func compatBoardRuns(t *testing.T, compatDir, version string) {
	fixture, err := filepath.Abs(compatDir) // the test changes directory
	if err != nil {
		t.Fatal(err)
	}
	compatCommit, err := readCompatCommit(fixture)
	if err != nil {
		t.Fatal(err)
	}
	before := compatHashOf(t, fixture)
	top := t.TempDir()
	root, home := filepath.Join(top, "project"), filepath.Join(top, "home")
	config := filepath.Join(home, ".config", "berimbau", "config.toml")
	compatCopy(t, filepath.Join(compatDir, "project"), root)
	compatCopy(t, filepath.Join(compatDir, "store"), filepath.Join(root, ".berimbau", "store"))
	if err := os.Rename(filepath.Join(root, "gitignore"), filepath.Join(root, ".gitignore")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(compatDir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	write(t, config, string(data), 0o644)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("BERIMBAU_CONFIG", config)

	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "berimbau compat")
		t.Setenv("GIT_"+who+"_EMAIL", "compat@example.invalid")
		t.Setenv("GIT_"+who+"_DATE", "2026-01-01T00:00:00 +0000")
	}
	git := func(args ...string) string {
		out, err := gitrepo.Run(context.Background(), root, args...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	git("init", "-q", "-b", "main")
	git("add", ".berimbau", ".gitignore", "README.md")
	git("commit", "-q", "-m", "frozen "+version+" board")
	if got := git("rev-parse", "HEAD"); got != compatCommit {
		t.Fatalf("the copy's commit is %s, want %s: the recipe no longer gives the recorded flow", got, compatCommit)
	}
	t.Chdir(root)
	t.Cleanup(func() { nothingLeft(t, filepath.Join(root, ".berimbau", "runs")) })

	// run runs one command with --json, requires success and decodes its output into v.
	run := func(v any, args ...string) (stderr string) {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := cli.Main(append(args, "--json"), strings.NewReader(""), &out, &errOut, gitrepo.New); code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, &errOut)
		}
		if err := json.Unmarshal(out.Bytes(), v); err != nil {
			t.Fatalf("berimbau %v: %v\n%s", args, err, &out)
		}
		return errOut.String()
	}
	card := func(id string) (c compatCard) {
		t.Helper()
		run(&c, "card", id)
		return c
	}

	var status struct{ Cards []compatCard }
	if stderr := run(&status, "status"); stderr != "" {
		t.Fatalf("status warns: %s", stderr) // a board that does not load only warns
	}
	find := func(title string) compatCard {
		t.Helper()
		for _, c := range status.Cards {
			if c.Title == title {
				return c
			}
		}
		t.Fatalf("status has no card %q: %+v", title, status.Cards)
		return compatCard{}
	}
	gated, loose := find("a card at the plan gate"), find("a card nobody took")
	// The copy is another checkout than the one that took the card: that is the only hold.
	if gated.Step != "plan" || gated.Status != "awaiting_human" || gated.Hold != nil && gated.Hold.Reason != "taken_elsewhere" {
		t.Errorf("gated card = %+v, hold %+v", gated, gated.Hold)
	}
	if loose.Step != "plan" || loose.Status != "idle" || loose.Hold == nil || loose.Hold.Reason != "needs_take" {
		t.Errorf("untaken card = %+v, hold %+v", loose, loose.Hold)
	}
	var closed struct{ Cards []compatCard }
	run(&closed, "status", "--done")
	found := false
	for _, c := range closed.Cards {
		if c.Title == "a finished card" {
			found = true
			if got := card(c.ID); got.Status != "done" {
				t.Errorf("done card = %+v", got)
			}
		}
	}
	if !found {
		t.Errorf("status --done has no card \"a finished card\": %+v", closed.Cards)
	}

	var res map[string]any // what the writing commands print
	run(&res, "take", gated.ID)
	run(&res, "ok", gated.ID)
	// tickUntil ticks until the card is as want says.
	tickUntil := func(id, what string, want func(compatCard) bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			c := card(id)
			if want(c) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("card %s never %s: %+v, hold %+v", id, what, c, c.Hold)
			}
			run(&res, "tick")
		}
	}
	tickUntil(gated.ID, "left plan", func(c compatCard) bool { return c.Step != "plan" })
	tickUntil(gated.ID, "done", func(c compatCard) bool { return c.Status == "done" })

	var trial compatCard
	run(&trial, "add", "trial")
	tickUntil(trial.ID, "at the gate", func(c compatCard) bool { return c.Status == "awaiting_human" })
	run(&res, "ok", trial.ID)
	tickUntil(trial.ID, "done", func(c compatCard) bool { return c.Status == "done" })

	if after := compatHashOf(t, fixture); after != before {
		t.Errorf("the run changed %s", compatDir)
	}
}

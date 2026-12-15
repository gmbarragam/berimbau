package cli_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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

// gitIn runs git in dir through gitrepo, the one package that runs git. Its output is trimmed,
// which leaves a tar stream whole: it ends in zero bytes, not in whitespace.
func gitIn(dir string, args ...string) ([]byte, error) {
	out, err := gitrepo.Run(context.Background(), dir, args...)
	return []byte(out), err
}

// extractTar unpacks a tar stream into dir, keeping the executable bit and refusing a path that
// escapes dir.
func extractTar(dir string, data []byte) error {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		dest := filepath.Join(dir, filepath.FromSlash(h.Name))
		if rel, err := filepath.Rel(dir, dest); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("tar path %q escapes the folder", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			body, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if err := os.WriteFile(dest, body, mode); err != nil {
				return err
			}
			if err := os.Chmod(dest, mode); err != nil {
				return err
			}
		}
	}
}

// compatFiles is every file under dir: its slash path to its content and executable bit.
func compatFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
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
		files[filepath.ToSlash(rel)] = fmt.Sprintf("%t:%s", info.Mode()&0o111 != 0, data)
		return nil
	})
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return files
}

// frozenProblems is what is wrong with the folders of the published versions: for each tag in
// tags whose commit holds testdata/compat/<tag>, the folder under root must be what the tag
// holds (git archive of the tag in repo). A tag without the folder, and a folder without a tag,
// are not looked at.
func frozenProblems(t *testing.T, repo, root string, tags []string) (problems []string) {
	t.Helper()
	rel, err := filepath.Rel(repo, root)
	if err != nil {
		t.Fatal(err)
	}
	rel = filepath.ToSlash(rel)
	for _, tag := range tags {
		path := rel + "/" + tag
		if _, err := gitIn(repo, "cat-file", "-e", tag+":"+path); err != nil {
			continue // no folder at the tag
		}
		archive, err := gitIn(repo, "archive", "--format=tar", tag, "--", path)
		if err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		if err := extractTar(tmp, archive); err != nil {
			t.Fatal(err)
		}
		frozen := filepath.Join(tmp, filepath.FromSlash(path))
		disk := filepath.Join(root, tag)
		if compatHashOf(t, frozen) == compatHashOf(t, disk) {
			continue
		}
		want, got := compatFiles(t, frozen), compatFiles(t, disk)
		names := map[string]bool{}
		for n := range want {
			names[n] = true
		}
		for n := range got {
			names[n] = true
		}
		sorted := slices.Sorted(maps.Keys(names))
		for _, n := range sorted {
			w, inWant := want[n]
			g, inGot := got[n]
			var why string
			switch {
			case !inGot:
				why = "missing on disk"
			case !inWant:
				why = "added on disk"
			case w == g:
				continue
			case w[:strings.Index(w, ":")] != g[:strings.Index(g, ":")]:
				why = "mode differs"
			default:
				why = "content differs"
			}
			problems = append(problems, fmt.Sprintf("%s changed: %s (%s)\nthe folder of a published version is what its tag holds and is never edited", tag, n, why))
			break
		}
	}
	return problems
}

// noTagsVerdict is what the frozen test does when the repository has no release tags: fail
// when CI is set (a CI run that lost its tags must not pass unchecked), else skip.
func noTagsVerdict(ci string) string {
	if ci != "" {
		return "fail"
	}
	return "skip"
}

func TestCompatFixtureIsFrozen(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	tags, err := compatTags()
	if err != nil || len(tags) == 0 {
		msg := fmt.Sprintf("no release tags to tell the published versions by (a shallow clone?): %v", err)
		if noTagsVerdict(os.Getenv("CI")) == "fail" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}
	for _, p := range frozenProblems(t, "../..", compatRoot, tags) {
		t.Error(p)
	}
}

func TestCompatNoTagsVerdict(t *testing.T) {
	if got := noTagsVerdict(""); got != "skip" {
		t.Errorf("CI unset: %q", got)
	}
	if got := noTagsVerdict("true"); got != "fail" {
		t.Errorf("CI set: %q", got)
	}
}

// compatRepo is a throwaway git repository with testdata/compat/v1.0.0 committed and tagged.
func compatRepo(t *testing.T) (repo, root string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	repo = t.TempDir()
	root = filepath.Join(repo, "testdata", "compat")
	write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "init\n", 0o644)
	write(t, filepath.Join(root, "v1.0.0", "project", "run.sh"), "#!/bin/sh\n", 0o755)
	gitT(t, repo, "init", "-b", "main")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-m", "init")
	gitT(t, repo, "tag", "v1.0.0")
	return repo, root
}

func gitT(t *testing.T, repo string, args ...string) {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_SYSTEM": os.DevNull,
	} {
		t.Setenv(k, v)
	}
	if _, err := gitIn(repo, append([]string{"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...); err != nil {
		t.Fatal(err)
	}
}

func TestCompatFrozenAgainstTag(t *testing.T) {
	one := func(t *testing.T, got []string, names ...string) {
		t.Helper()
		if len(got) != 1 {
			t.Fatalf("want one problem, got %q", got)
		}
		for _, n := range append([]string{"v1.0.0"}, names...) {
			if !strings.Contains(got[0], n) {
				t.Errorf("problem %q does not name %q", got[0], n)
			}
		}
	}
	tags := []string{"v1.0.0"}
	cases := []struct {
		name  string
		tags  []string
		setup func(t *testing.T, repo, root string)
		want  []string // nil: no problem; else names the one problem holds
	}{
		{"unchanged", tags, func(t *testing.T, repo, root string) {}, nil},
		{"changed_file", tags, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "init \n", 0o644)
		}, []string{"cli.txt", "content differs"}},
		{"untracked_file", tags, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v1.0.0", "extra.txt"), "x\n", 0o644)
		}, []string{"extra.txt", "added on disk"}},
		{"mode_changed", tags, func(t *testing.T, repo, root string) {
			if err := os.Chmod(filepath.Join(root, "v1.0.0", "project", "run.sh"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, []string{"run.sh", "mode differs"}},
		{"deleted_file", tags, func(t *testing.T, repo, root string) {
			if err := os.Remove(filepath.Join(root, "v1.0.0", "cli.txt")); err != nil {
				t.Fatal(err)
			}
		}, []string{"cli.txt", "missing on disk"}},
		{"first_differing_file_only", tags, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "init \n", 0o644)
			write(t, filepath.Join(root, "v1.0.0", "project", "run.sh"), "#!/bin/sh\n# x\n", 0o755)
		}, []string{"cli.txt"}},
		{"folder_edited_in_a_later_commit", tags, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "later\n", 0o644)
			gitT(t, repo, "commit", "-a", "-m", "edit after the tag")
		}, []string{"cli.txt"}},
		{"tag_without_folder", []string{"v0.1.0", "v1.0.0"}, func(t *testing.T, repo, root string) {
			gitT(t, repo, "checkout", "--orphan", "old")
			gitT(t, repo, "rm", "-rf", "-q", ".")
			gitT(t, repo, "commit", "--allow-empty", "-m", "before the folder")
			gitT(t, repo, "tag", "v0.1.0")
			gitT(t, repo, "checkout", "-f", "main")
		}, nil},
		{"unpublished_folder", tags, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v2.0.0", "cli.txt"), "new\n", 0o644)
		}, nil},
		{"empty_tags", nil, func(t *testing.T, repo, root string) {
			write(t, filepath.Join(root, "v1.0.0", "cli.txt"), "changed\n", 0o644)
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, root := compatRepo(t)
			c.setup(t, repo, root)
			got := frozenProblems(t, repo, root, c.tags)
			if c.want == nil {
				if len(got) > 0 {
					t.Fatalf("no problem expected, got %q", got)
				}
				return
			}
			one(t, got, c.want...)
		})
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

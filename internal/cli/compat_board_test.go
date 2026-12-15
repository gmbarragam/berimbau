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
	"strings"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

const (
	compatDir = "../../testdata/compat/v0.2.0"
	// compatHash is compatHashOf the fixture. It never changes: see compatDir/README.md.
	compatHash = "26b41e45b97195a7883bd491b12e501f4f6d34f47f4a319ab1f34eea857b88ad"
	// compatCommit is the commit v0.2.0's update recorded as the active flow.
	compatCommit = "bda369239cf9769c7f66ad224181030066716e64"
)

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

func TestCompatFixtureIsFrozen(t *testing.T) {
	if got := compatHashOf(t, compatDir); got != compatHash {
		t.Errorf("%s changed: hash %s, want %s\nthe fixture is what v0.2.0 wrote and is never edited", compatDir, got, compatHash)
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

// TestCompatBoardRuns runs this build on a copy of the board v0.2.0 wrote.
func TestCompatBoardRuns(t *testing.T) {
	if !isolate(t) {
		return
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on PATH")
	}
	fixture, err := filepath.Abs(compatDir) // the test changes directory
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
	git("commit", "-q", "-m", "frozen v0.2.0 board")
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
	const done = "01m9t7839rktynacempk5px43z"
	if c := card(done); c.Title != "a finished card" || c.Status != "done" {
		t.Errorf("done card = %+v", c)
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

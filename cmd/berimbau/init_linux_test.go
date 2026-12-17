package main_test

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// initWorld is a throwaway machine for `berimbau init`: its own HOME, XDG and temporary
// directories, a git repository with a go.mod, and a PATH of links with no claude and
// no gh, where systemctl and loginctl are fakes.
type initWorld struct {
	t                        *testing.T
	bin, path, repo, tmp     string
	config, unit             string
	systemctlLog, state, lin string
	env                      []string
}

func newInitWorld(t *testing.T, bin string) *initWorld {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, xdg := filepath.Join(root, "home"), filepath.Join(root, "xdg")
	w := &initWorld{t: t, bin: bin, path: filepath.Join(root, "bin"), repo: filepath.Join(root, "repo"),
		tmp: filepath.Join(root, "tmp"), config: filepath.Join(xdg, "berimbau", "config.toml"),
		unit:         filepath.Join(xdg, "systemd", "user", "berimbau.service"),
		systemctlLog: filepath.Join(root, "systemctl.log"), state: filepath.Join(root, "systemctl.state"),
		lin: filepath.Join(root, "linger")}
	for _, d := range []string{home, w.path, w.repo, w.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"sh", "git", "cat", "dirname", "basename", "mkdir", "rm", "grep", "sed", "tr", "cut",
		"head", "tail", "env", "sleep", "date", "mktemp", "chmod", "mv", "cp", "ln", "wc", "sort", "uname"} {
		w.link(name)
	}
	write(t, w.state, "inactive\n")
	write(t, w.lin, "no\n")
	w.program("systemctl", "echo \"$*\" >>'"+w.systemctlLog+"'\n"+
		"case \"$2\" in\nenable) echo active >'"+w.state+"';;\nis-active) cat '"+w.state+"';;\nshow) echo 0;;\nesac\n")
	w.program("loginctl", "cat '"+w.lin+"'\n")
	write(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = t\n\temail = t@example.test\n[commit]\n\tgpgsign = false\n")
	w.env = []string{"PATH=" + w.path, "HOME=" + home, "XDG_CONFIG_HOME=" + xdg,
		"XDG_STATE_HOME=" + filepath.Join(root, "state"), "TMPDIR=" + w.tmp}
	write(t, filepath.Join(w.repo, "go.mod"), "module example.test/app\n")
	w.sh("git init -q -b main && git add go.mod && git commit -qm first")
	return w
}

// link puts the machine's program on the world's PATH.
func (w *initWorld) link(name string) {
	w.t.Helper()
	real, err := exec.LookPath(name)
	if err != nil {
		w.t.Skipf("no %s on PATH", name)
	}
	if err := os.Symlink(real, filepath.Join(w.path, name)); err != nil {
		w.t.Fatal(err)
	}
}

// program puts a shell script on the world's PATH.
func (w *initWorld) program(name, body string) {
	w.t.Helper()
	p := filepath.Join(w.path, name)
	write(w.t, p, "#!/bin/sh\n"+body)
	if err := os.Chmod(p, 0o755); err != nil {
		w.t.Fatal(err)
	}
}

func (w *initWorld) sh(script string) string {
	w.t.Helper()
	cmd := exec.Command("sh", "-ec", script)
	cmd.Dir, cmd.Env = w.repo, w.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		w.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (w *initWorld) read(path string) string {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return string(data)
}

// exchange is one prompt the screen is to show and the keys typed at it.
type exchange struct{ prompt, keys string }

// The prompts, by a part of each that no other has.
const (
	askPlatform = "Platform local|github"
	askRunner   = "Runner claude|none"
	askTest     = "Test command"
	askCommit   = "Commit these?"
	askRepos    = "Another repository"
	askPush     = "Push to "
	askService  = "Install the service"
	askTrial    = "Run a trial card"
)

// enter is Enter at every prompt of a local repository with no upstream and no service.
func enter(prompts ...string) []exchange {
	var all []exchange
	for _, p := range prompts {
		all = append(all, exchange{p, "\n"})
	}
	return all
}

var allDefaults = []string{askPlatform, askRunner, askTest, askRepos, askCommit, askService, askTrial}

// terminal is `berimbau init` with no argument on a pseudo-terminal: it types each
// exchange's keys when its prompt shows and returns the screen and the exit code.
func (w *initWorld) terminal(exchanges []exchange) (string, int) {
	w.t.Helper()
	master, slave := pty(w.t)
	cmd := exec.Command(w.bin, "init")
	cmd.Dir, cmd.Env = w.repo, w.env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { cmd.Process.Kill() })
	slave.Close() // the child's copies are the last: the master reads to their end
	var seen screen
	read := make(chan struct{})
	go func() { seen.read(master); close(read) }()
	for _, e := range exchanges {
		seen.wait(w.t, e.prompt)
		if _, err := io.WriteString(master, e.keys); err != nil {
			w.t.Fatal(err)
		}
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	deadline := time.After(60 * time.Second)
	for _, done := range []chan struct{}{exited, read} {
		select {
		case <-done:
		case <-deadline:
			seen.mu.Lock()
			defer seen.mu.Unlock()
			w.t.Fatalf("init did not end:\n%s", seen.all.String())
		}
	}
	text := strings.ReplaceAll(seen.all.String(), "\r", "")
	w.t.Logf("$ berimbau init    (exit %d)\n%s", cmd.ProcessState.ExitCode(), text)
	return text, cmd.ProcessState.ExitCode()
}

func says(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("the output does not say %q", p)
		}
	}
}

func silent(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if strings.Contains(text, p) {
			t.Errorf("the output says %q", p)
		}
	}
}

// noTrialLeft checks that the trial's repository is gone and that only the project is
// registered.
func (w *initWorld) noTrialLeft() {
	w.t.Helper()
	left, err := filepath.Glob(filepath.Join(w.tmp, "berimbau-trial*"))
	if err != nil || len(left) > 0 {
		w.t.Errorf("trial directories left: %v %v", left, err)
	}
	registry := w.read(filepath.Join(filepath.Dir(w.config), "boards.toml"))
	if strings.Count(registry, "path =") != 1 || !strings.Contains(registry, w.repo) {
		w.t.Errorf("boards.toml:\n%s", registry)
	}
}

func TestGuidedInitAllDefaults(t *testing.T) {
	w := newInitWorld(t, build(t))
	out, code := w.terminal(enter(allDefaults...))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "runner: none is the default: claude and python3 not on PATH", "files to commit:", ".berimbau/board.toml",
		"committed: add berimbau board", " is active", "lingering is off", "sudo loginctl enable-linger "+w.sh("id -un 2>/dev/null || echo $USER"),
		"$ berimbau status --done", "done", "daily use:")
	silent(t, out, "auto-merge?", "the trial card failed", "uncommitted changes")
	if got := w.sh("git log --format=%s -1"); got != "add berimbau board" {
		t.Errorf("last commit %q", got)
	}
	for _, f := range strings.Fields(w.sh("git show --name-only --format= HEAD")) {
		if f != ".gitignore" && !strings.HasPrefix(f, ".berimbau/") {
			t.Errorf("the commit holds %s", f)
		}
	}
	if got := w.sh("git rev-list --count HEAD"); got != "2" {
		t.Errorf("%s commits", got)
	}
	if got := w.sh("git status --porcelain"); got != "" {
		t.Errorf("not committed: %s", got)
	}
	says(t, w.read(w.systemctlLog), "--user enable --now berimbau.service")
	w.noTrialLeft()
}

func TestGuidedInitClaudeDefaultSpendsNothing(t *testing.T) {
	w := newInitWorld(t, build(t))
	calls := filepath.Join(w.tmp, "claude.log")
	w.program("claude", "echo \"$*\" >>'"+calls+"'\n")
	w.link("python3")
	out, code := w.terminal(enter(allDefaults...))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "Runner claude|none [claude]", "Test command, from go.mod [go test ./...]", "created .berimbau/ with runner claude",
		"$ berimbau status --done")
	silent(t, out, "the trial card failed", "cards will park")
	if got := w.read(calls); got != "" {
		t.Errorf("claude was called: %s", got)
	}
	says(t, w.read(filepath.Join(w.repo, ".berimbau", "checks", "tests")), "go test ./...")
	w.noTrialLeft()
}

func TestInitAsksNothing(t *testing.T) {
	bin := build(t)
	// initFiles lists what init wrote.
	initFiles := func(w *initWorld) string {
		return w.sh("git status --porcelain --untracked-files=all")
	}
	piped := func(w *initWorld, args ...string) string {
		cmd := exec.Command(w.bin, append([]string{"init"}, args...)...)
		cmd.Dir, cmd.Env = w.repo, w.env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("piped init: %v\n%s", err, out)
		}
		return string(out)
	}
	for _, c := range []struct {
		name                string
		args                []string
		env                 []string
		stdinTTY, stdoutTTY bool
	}{
		{"flags on a terminal", []string{"--runner", "none"}, nil, true, true},
		{"piped stdin", nil, nil, false, true},
		{"stdout not a terminal", nil, nil, true, false},
		{"inside a check", nil, []string{"BERIMBAU_CONTRACT=1"}, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			today := newInitWorld(t, bin)
			want := piped(today, c.args...)
			w := newInitWorld(t, bin)
			master, slave := pty(t)
			cmd := exec.Command(bin, append([]string{"init"}, c.args...)...)
			cmd.Dir, cmd.Env = w.repo, append(slices.Clone(w.env), c.env...)
			var buf, errOut strings.Builder
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("\n"), &buf, &errOut
			if c.stdinTTY {
				cmd.Stdin = slave
			}
			if c.stdoutTTY {
				cmd.Stdout = slave
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cmd.Process.Kill() })
			slave.Close()
			var seen screen
			read := make(chan struct{})
			go func() { seen.read(master); close(read) }()
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case err := <-exited:
				if err != nil {
					t.Fatalf("init: %v\n%s", err, errOut.String())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("init did not end: it asked")
			}
			out := buf.String()
			if c.stdoutTTY {
				<-read
				out = strings.ReplaceAll(seen.all.String(), "\r", "")
			}
			// The two worlds differ only in their directory.
			if got := strings.ReplaceAll(out, filepath.Dir(w.repo), filepath.Dir(today.repo)); got != want {
				t.Errorf("output:\n%s\nwant:\n%s", got, want)
			}
			says(t, out, "\nnext:\n")
			silent(t, out, askPlatform, askCommit)
			if got, want := initFiles(w), initFiles(today); got != want {
				t.Errorf("files:\n%s\nwant:\n%s", got, want)
			}
			if got := w.sh("git rev-list --count HEAD"); got != "1" {
				t.Errorf("%s commits", got)
			}
			if got := w.read(w.systemctlLog); got != "" {
				t.Errorf("systemctl was called: %s", got)
			}
		})
	}
}

func TestGuidedInitRefusesBeforeAsking(t *testing.T) {
	bin := build(t)
	for name, c := range map[string]struct{ prepare, want string }{
		"a board already": {"mkdir .berimbau", "already has a .berimbau/: init never overwrites a board"},
		"no repository":   {"rm -rf .git", "is not in a git repository: run git init first"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newInitWorld(t, bin)
			w.sh(c.prepare)
			out, code := w.terminal(nil)
			if code != 1 {
				t.Errorf("exit %d", code)
			}
			says(t, out, c.want)
			silent(t, out, askPlatform)
		})
	}
}

func TestGuidedInitEOF(t *testing.T) {
	w := newInitWorld(t, build(t))
	write(t, filepath.Join(w.repo, ".gitignore"), "bin/\n")
	out, code := w.terminal([]exchange{{askPlatform, "\x04"}})
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	says(t, out, "no answer (end of input)")
	if _, err := os.Stat(filepath.Join(w.repo, ".berimbau")); !os.IsNotExist(err) {
		t.Errorf(".berimbau/: %v", err)
	}
	if got := w.read(filepath.Join(w.repo, ".gitignore")); got != "bin/\n" {
		t.Errorf(".gitignore = %q", got)
	}
}

// boardFiles is what init wrote: the name, mode and content of every file under
// .berimbau/, and .gitignore.
func (w *initWorld) boardFiles() string {
	w.t.Helper()
	var all strings.Builder
	add := func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name, err := filepath.Rel(w.repo, path)
		fmt.Fprintf(&all, "== %s %v\n%s", name, info.Mode(), w.read(path))
		return err
	}
	for _, root := range []string{".berimbau", ".gitignore"} {
		if err := filepath.WalkDir(filepath.Join(w.repo, root), add); err != nil {
			w.t.Fatal(err)
		}
	}
	return all.String()
}

func TestGuidedInitPickerSameBoardAsTyped(t *testing.T) {
	bin := build(t)
	const askMerge = "auto-merge"
	typed := newInitWorld(t, bin)
	_, code := typed.terminal([]exchange{{askPlatform, "github\n"}, {askRunner, "\n"}, {askTest, "\n"},
		{askRepos, "\n"}, {askMerge, "\n"}, {askCommit, "n\n"}})
	if code != 0 {
		t.Fatalf("typed: exit %d", code)
	}
	picked := newInitWorld(t, bin)
	picked.env = append(picked.env, "TERM=xterm")
	out, code := picked.terminal([]exchange{{askPlatform, "\x1b[B\r"}, {askRunner, "\r"}, {askTest, "\n"},
		{askRepos, "\n"}, {askMerge, "\r"}, {askCommit, "n\r"}})
	if code != 0 {
		t.Fatalf("picked: exit %d", code)
	}
	says(t, out, "Platform local|github: github", "> local   no pull requests (default)")
	if got, want := picked.boardFiles(), typed.boardFiles(); got != want {
		t.Errorf("picked board:\n%s\ntyped board:\n%s", got, want)
	}
}

func TestGuidedInitPickerNoAtCommit(t *testing.T) {
	w := newInitWorld(t, build(t))
	w.env = append(w.env, "TERM=xterm")
	out, code := w.terminal([]exchange{{askPlatform, "\r"}, {askRunner, "\r"}, {askTest, "\n"},
		{askRepos, "\n"}, {askCommit, "n\r"}})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "Commit these?: no", "\nnext:\n", `git commit -m "add berimbau board"`)
	silent(t, out, " is active", askService)
	if got := w.sh("git rev-list --count HEAD"); got != "1" {
		t.Errorf("%s commits", got)
	}
}

func TestGuidedInitPickerCancel(t *testing.T) {
	bin := build(t)
	for name, keys := range map[string]string{"esc": "\x1b", "ctrl-c": "\x03"} {
		t.Run(name, func(t *testing.T) {
			w := newInitWorld(t, bin)
			w.env = append(w.env, "TERM=xterm")
			write(t, filepath.Join(w.repo, ".gitignore"), "bin/\n")
			out, code := w.terminal([]exchange{{askPlatform, keys}})
			if code != 1 {
				t.Errorf("exit %d", code)
			}
			says(t, out, "> local", "no answer (end of input)")
			if _, err := os.Stat(filepath.Join(w.repo, ".berimbau")); !os.IsNotExist(err) {
				t.Errorf(".berimbau/: %v", err)
			}
			if got := w.read(filepath.Join(w.repo, ".gitignore")); got != "bin/\n" {
				t.Errorf(".gitignore = %q", got)
			}
		})
	}
}

func TestGuidedInitAnswers(t *testing.T) {
	w := newInitWorld(t, build(t))
	out, code := w.terminal([]exchange{
		{askPlatform, "gitlab\n"}, {askPlatform, "\n"}, {askRunner, "\n"},
		{askTest, "make check\n"}, {askRepos, "\n"}, {askCommit, "n\n"},
	})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "answer local or github", "test command: make check (from your answer)")
	silent(t, out, "auto-merge?")
	says(t, w.read(filepath.Join(w.repo, ".berimbau", "checks", "tests")), "make check")
}

func TestGuidedInitDeclines(t *testing.T) {
	bin := build(t)
	t.Run("the commit", func(t *testing.T) {
		w := newInitWorld(t, bin)
		out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos), exchange{askCommit, "n\n"}))
		if code != 0 {
			t.Errorf("exit %d", code)
		}
		says(t, out, "\nnext:\n", `git commit -m "add berimbau board"`)
		silent(t, out, " is active", askService, askTrial)
		if got := w.sh("git rev-list --count HEAD"); got != "1" {
			t.Errorf("%s commits", got)
		}
	})
	t.Run("the service and the trial", func(t *testing.T) {
		w := newInitWorld(t, bin)
		out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit),
			exchange{askService, "n\n"}, exchange{askTrial, "n\n"}))
		if code != 0 {
			t.Errorf("exit %d", code)
		}
		says(t, out, "no service: run `berimbau serve`", "daily use:")
		silent(t, out, "$ berimbau add", "lingering")
		silent(t, w.read(w.systemctlLog), "enable")
		if _, err := os.Stat(w.unit); !os.IsNotExist(err) {
			t.Errorf("the unit: %v", err)
		}
	})
}

// noServiceNoTrial answers n to the two offers after the board is active.
var noServiceNoTrial = []exchange{{askService, "n\n"}, {askTrial, "n\n"}}

func TestGuidedInitKeepsStagedFiles(t *testing.T) {
	w := newInitWorld(t, build(t))
	write(t, filepath.Join(w.repo, "other.txt"), "mine\n")
	w.sh("git add other.txt")
	_, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit), noServiceNoTrial...))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	silent(t, w.sh("git show --name-only --format= HEAD"), "other.txt")
	if got := w.sh("git diff --cached --name-only"); got != "other.txt" {
		t.Errorf("staged: %q", got)
	}
}

func TestGuidedInitDirtyGitignore(t *testing.T) {
	w := newInitWorld(t, build(t))
	write(t, filepath.Join(w.repo, ".gitignore"), "bin/\n")
	w.sh("git add .gitignore && git commit -qm ignore")
	write(t, filepath.Join(w.repo, ".gitignore"), "bin/\nout/\n")
	out, _ := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos), exchange{askCommit, "n\n"}))
	before, _, ok := strings.Cut(out, askCommit)
	if !ok || !strings.Contains(before, ".gitignore had uncommitted changes before init: they are included.") {
		t.Errorf("not announced before the question:\n%s", out)
	}
}

func TestGuidedInitUpstream(t *testing.T) {
	bin := build(t)
	tracked := func(t *testing.T) *initWorld {
		w := newInitWorld(t, bin)
		w.sh("git init -q --bare -b main ../remote.git && git remote add origin ../remote.git && git push -qu origin main")
		return w
	}
	remoteHead := func(w *initWorld) string { return w.sh("git -C ../remote.git log -1 --format=%s main") }
	t.Run("push", func(t *testing.T) {
		w := tracked(t)
		out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit, askPush), noServiceNoTrial...))
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
		says(t, out, "Push to origin/main? [Y/n]", " is active")
		if got := remoteHead(w); got != "add berimbau board" {
			t.Errorf("remote head %q", got)
		}
	})
	t.Run("declined", func(t *testing.T) {
		w := tracked(t)
		out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit),
			exchange{askPush, "n\n"}, exchange{askService, "n\n"}))
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
		says(t, out, "committed but not pushed", "  git push\n  berimbau update --yes\n")
		silent(t, out, " is active", askTrial)
		if got := remoteHead(w); got != "first" {
			t.Errorf("remote head %q", got)
		}
	})
}

func TestGuidedInitCommitFails(t *testing.T) {
	w := newInitWorld(t, build(t))
	w.sh("printf '#!/bin/sh\\necho the hook says no >&2\\nexit 1\\n' >.git/hooks/pre-commit && chmod +x .git/hooks/pre-commit")
	out, code := w.terminal(enter(askPlatform, askRunner, askTest, askRepos, askCommit))
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	says(t, out, "the hook says no", `git add .berimbau .gitignore && git commit -m "add berimbau board"`, "berimbau update --yes")
	silent(t, out, askService, " is active")
	if _, err := os.Stat(filepath.Join(w.repo, ".berimbau", "board.toml")); err != nil {
		t.Errorf("the board is gone: %v", err)
	}
}

func TestGuidedInitServiceActive(t *testing.T) {
	w := newInitWorld(t, build(t))
	write(t, w.unit, "[Service]\n")
	write(t, w.state, "active\n")
	write(t, w.lin, "yes\n")
	out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit), exchange{askTrial, "n\n"}))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "the service is already installed and active")
	silent(t, out, askService, "linger")
	silent(t, w.read(w.systemctlLog), "enable")
}

func TestGuidedInitServiceFails(t *testing.T) {
	w := newInitWorld(t, build(t))
	w.program("systemctl", "echo 'Failed to connect to bus' >&2\nexit 1\n")
	// The trial is offered and declined: its supervisor's handshake can run out on a
	// loaded machine, and TestGuidedInitAllDefaults runs it.
	out, code := w.terminal(append(enter(askPlatform, askRunner, askTest, askRepos, askCommit, askService),
		exchange{askTrial, "n\n"}))
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	says(t, out, "the service was not installed:", "Failed to connect to bus", "run `berimbau serve`")
	silent(t, out, "lingering")
	w.noTrialLeft()
}

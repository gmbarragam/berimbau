package main_test

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// screen collects what the pty master reads.
type screen struct {
	mu   sync.Mutex
	all  strings.Builder
	seen int // how much of all a wait has consumed
}

func (s *screen) read(f *os.File) {
	buf := make([]byte, 4096)
	for {
		n, err := f.Read(buf)
		s.mu.Lock()
		s.all.Write(buf[:n])
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// wait blocks until want shows up after what the last wait consumed.
func (s *screen) wait(t *testing.T, want string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		text := s.all.String()
		at := strings.Index(text[s.seen:], want)
		if at >= 0 {
			s.seen += at + len(want)
		}
		s.mu.Unlock()
		if at >= 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the screen never showed %q:\n%s", want, text)
		}
	}
}

func pty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return m, s
}

// TestInboxInteractivePTY drives the built binary through a pseudo-terminal: approve a
// gate, answer a held card, quit, and find the terminal as it was.
func TestInboxInteractivePTY(t *testing.T) {
	// Serial: signal.Ignore and signal.Notify change this whole process, and every child inherits it.
	master, slave := pty(t)
	c := newCLI(t, build(t), config)
	root := filepath.Dir(c.configPath)
	write(t, filepath.Join(root, ".berimbau", "board.toml"),
		"[[step]]\nid = \"build\"\nagents = [{ name = \"ask\" }]\nnext = \"review\"\n\n[[step]]\nid = \"review\"\ngate = \"human\"\n")
	agent := filepath.Join(root, ".berimbau", "agents", "ask")
	write(t, agent, "#!/bin/sh\nprintf '%s' '{\"text\":{\"summary\":\"which database?\"}}' > \"$BERIMBAU_RUN_DIR/meta.json\"\nexit 76\n")
	if err := os.Chmod(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	// The binary takes a card only on a committed flow. The scratch repository is made
	// by a shell script: berimbau's own Go code runs git in internal/flow/gitrepo only.
	scratch := exec.Command("sh", "-ec", "git init -q\ngit add .berimbau/board.toml .berimbau/agents\n"+
		"git -c user.name=t -c user.email=t@example.test -c commit.gpgsign=false commit -qm board")
	scratch.Dir = root
	scratch.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	if out, err := scratch.CombinedOutput(); err != nil {
		t.Fatalf("scratch repository: %v\n%s", err, out)
	}
	mustRun := func(args ...string) string {
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
		}
		return out
	}
	mustRun("update", "--yes")
	var gate, held card
	c.ok(&gate, "add", "ship the page")
	c.ok(&gate, "move", gate.ID, "review")
	c.ok(&held, "add", "pick a store")
	for end := time.Now().Add(20 * time.Second); gate.Status != "awaiting_human" || held.Status != "awaiting_human"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("gate %+v, held %+v", gate, held)
		}
		mustRun("tick")
		c.ok(&gate, "card", gate.ID)
		c.ok(&held, "card", held.ID)
	}
	t.Logf("$ berimbau inbox\n%s", mustRun("inbox"))
	out, refusal, code := c.run("inbox", "-i")
	if code != 1 || out != "" || !strings.Contains(refusal, "needs a terminal on stdin and stdout") {
		t.Fatalf("piped inbox -i: exit %d, stdout %q, stderr %q", code, out, refusal)
	}
	t.Logf("$ berimbau inbox -i | cat    (exit %d)\n%s", code, refusal)

	before, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 30, Col: 110}); err != nil {
		t.Fatal(err)
	}
	var errOut strings.Builder
	start := func() (*os.Process, <-chan error) {
		cmd := exec.Command(c.bin, "inbox", "-i")
		cmd.Dir = c.dir
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "BERIMBAU_CONFIG=" + c.configPath}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, &errOut
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		t.Cleanup(func() { cmd.Process.Kill() })
		return cmd.Process, exited
	}
	restored := func(when string) {
		t.Helper()
		after, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		if *after != *before {
			t.Errorf("%s: termios = %+v, before = %+v", when, after, before)
		}
	}
	var seen screen
	go seen.read(master)
	_, exited := start()
	press := func(keys, then string) {
		t.Helper()
		if _, err := master.WriteString(keys); err != nil {
			t.Fatal(err)
		}
		seen.wait(t, then)
	}

	seen.wait(t, "q quit")
	// Newest first: the held card, then the gate.
	press("\x1b[B", "a approve")
	press("a", "[y/N]")
	press("y", "inbox: 1 of 1")
	seen.wait(t, "q quit")
	press("\r", "last run: which database?")
	seen.wait(t, "esc back")
	press("r", "ctrl-d: send")
	press("use sqlite", "use sqlite")
	press("\x04", "q quit")
	if _, err := master.WriteString("q"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil || errOut.Len() > 0 {
			t.Fatalf("inbox -i: %v\n%s", err, errOut.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("inbox -i did not exit on q")
	}

	restored("after q")
	seen.mu.Lock()
	transcript := strings.ReplaceAll(strings.ReplaceAll(seen.all.String(), "\x1b[H\x1b[2J", "\n--- screen ---\n"), "\r", "")
	seen.mu.Unlock()
	t.Logf("$ berimbau inbox -i%s", transcript)

	// A child inherits what this process ignores, and these tests may run under nohup.
	// A signal caught here is at its default in the child.
	caught := make(chan os.Signal, 1)
	signal.Notify(caught, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(caught)

	// Under nohup the session ignores SIGHUP: it stays raw and goes on taking keys.
	signal.Ignore(syscall.SIGHUP)
	nohup, ended := start()
	signal.Notify(caught, syscall.SIGHUP)
	seen.wait(t, "q quit")
	if err := nohup.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // nothing to wait for: the signal must do nothing
	during, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	if during.Lflag&unix.ICANON != 0 {
		t.Error("an ignored SIGHUP took the terminal out of raw mode")
	}
	press("j", "q quit")
	if _, err := master.WriteString("q"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("inbox -i after an ignored SIGHUP: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("inbox -i did not exit on q after an ignored SIGHUP")
	}
	restored("after an ignored SIGHUP")

	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		p, exited := start()
		seen.wait(t, "q quit")
		if err := p.Signal(sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
			t.Fatalf("inbox -i outlived %v", sig)
		}
		restored(sig.String())
	}
	for id, kind := range map[string]string{gate.ID: "approved", held.ID: "rejected"} {
		var got card
		c.ok(&got, "card", id)
		n := 0
		for _, e := range got.Events {
			if e.Kind == kind {
				n++
			}
		}
		if n != 1 {
			t.Errorf("card %s has %d %s events", got.Title, n, kind)
		}
	}
}

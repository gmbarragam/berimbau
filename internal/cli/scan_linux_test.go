package cli_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/flow/gitrepo"
)

// interact runs `boards scan -i` on a pseudo-terminal with typed typed ahead. screen is
// all the terminal showed.
func (w *scanWorld) interact(typed string) (screen, stderr string, code int) {
	w.t.Helper()
	master, slave := terminal(w.t)
	var shown bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		io.Copy(&shown, master) // ends with an error when the slave closes
	}()
	if _, err := master.WriteString(typed); err != nil {
		w.t.Fatal(err)
	}
	var errb bytes.Buffer
	code = cli.Main([]string{"boards", "scan", "-i"}, slave, slave, &errb, gitrepo.New)
	slave.Close()
	<-done
	return strings.ReplaceAll(shown.String(), "\r\n", "\n"), errb.String(), code
}

func registered(t *testing.T, root string) (b boards.Board, ok bool) {
	t.Helper()
	reg, err := boards.LoadDefault()
	if err != nil {
		t.Fatal(err)
	}
	return reg.Find(root)
}

func TestBoardsScanInteractive(t *testing.T) {
	w := newScanWorld(t)
	a, b, c, d := w.boardRepo("a"), w.boardRepo("b"), w.boardRepo("c"), w.boardRepo("d")
	e := w.repo("e")
	screen, errOut, code := w.interact("run\npaused\nskip\n\nbogus\nskip\n")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, screen, errOut)
	}
	if got, ok := registered(t, a); !ok || got.Paused {
		t.Errorf("run: %+v %v", got, ok)
	}
	if got, ok := registered(t, b); !ok || !got.Paused {
		t.Errorf("paused: %+v %v", got, ok)
	}
	for _, p := range []string{c, d, e} {
		if _, ok := registered(t, p); ok {
			t.Errorf("%s is registered", p)
		}
	}
	if !strings.Contains(screen, "answer setup or skip\n") {
		t.Errorf("an unknown word was not asked again:\n%s", screen)
	}
	if _, err := os.Stat(filepath.Join(e, ".berimbau")); !os.IsNotExist(err) {
		t.Errorf("skip made a board: %v", err)
	}
}

// On a terminal that moves the cursor the picks of scan -i are lists, as init's are.
func TestBoardsScanInteractiveList(t *testing.T) {
	w := newScanWorld(t)
	t.Setenv("TERM", "xterm")
	a := w.boardRepo("a")
	// The cursor starts on skip: one up is paused. The Ctrl-D ends a typed prompt, which
	// would otherwise wait for ever.
	screen, errOut, code := w.interact("\x1b[A\r\x04")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, screen, errOut)
	}
	if got, ok := registered(t, a); !ok || !got.Paused {
		t.Errorf("paused: %+v %v\n%s", got, ok, screen)
	}
}

// A board deleted from disk but not from HEAD never registers the project above it.
func TestBoardsScanInteractiveBoardGone(t *testing.T) {
	w := newScanWorld(t)
	writeBoardFile(t, w.base)
	repo := w.boardRepo("a")
	if err := os.RemoveAll(filepath.Join(repo, ".berimbau")); err != nil {
		t.Fatal(err)
	}
	screen, errOut, code := w.interact("run\n")
	if code == 0 || !strings.Contains(errOut, "not on disk") {
		t.Errorf("exit %d\n%s%s", code, screen, errOut)
	}
	if _, ok := registered(t, w.base); ok {
		t.Error("the parent project was registered")
	}
}

// The command printed for an uncommitted board can be pasted whatever the path holds.
func TestBoardsScanInteractiveQuotesPath(t *testing.T) {
	w := newScanWorld(t)
	repo := w.repo("my project")
	writeBoardFile(t, repo)
	screen, errOut, code := w.interact("")
	if code != 0 || !strings.Contains(screen, "berimbau boards add '"+repo+"'\n") {
		t.Errorf("exit %d\n%s%s", code, screen, errOut)
	}
}

func TestBoardsScanInteractiveSetup(t *testing.T) {
	w := newScanWorld(t)
	repo := w.repo("a")
	// setup, platform, runner, test, no other repository, commit, no service, no trial
	screen, errOut, code := w.interact("setup\nlocal\nnone\n\n\ny\nn\nn\n")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, screen, errOut)
	}
	if _, err := os.Stat(filepath.Join(repo, ".berimbau", "board.toml")); err != nil {
		t.Error(err)
	}
	if _, ok := registered(t, repo); !ok {
		t.Errorf("not registered:\n%s", screen)
	}
	if wd, err := os.Getwd(); err != nil || wd != w.base {
		t.Errorf("working directory %q %v, want %q", wd, err, w.base)
	}
}

func TestBoardsScanInteractiveEndOfInput(t *testing.T) {
	w := newScanWorld(t)
	a, b := w.boardRepo("a"), w.boardRepo("b")
	w.repo("c")
	screen, errOut, code := w.interact("run\n\x04")
	if code == 0 || !strings.Contains(errOut, "no answer") || strings.Contains(screen, "has no board") {
		t.Errorf("exit %d\n%s%s", code, screen, errOut)
	}
	if _, ok := registered(t, a); !ok {
		t.Error("the pick made did not stay")
	}
	if _, ok := registered(t, b); ok {
		t.Error("the end of the input registered a board")
	}
}

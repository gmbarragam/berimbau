package cli_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"berimbau/internal/cli"
)

// listTerminal is terminal with the master read, so that writes to the slave do not block.
func listTerminal(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, slave = terminal(t)
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, master); close(done) }()
	t.Cleanup(func() {
		slave.Close() // the last one: the read of the master ends
		<-done
	})
	return master, slave
}

func termios(t *testing.T, f *os.File) unix.Termios {
	t.Helper()
	got, err := unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	return *got
}

// writer calls its function at each write.
type writer func()

func (w writer) Write(p []byte) (int, error) {
	w()
	return len(p), nil
}

func TestPickerRestoresTerminal(t *testing.T) {
	for _, c := range []struct {
		name, keys string
		ended      bool // the input holds nothing
		panics     bool
		want       error
	}{
		{name: "pick", keys: "\r"},
		{name: "esc", keys: "\x1b", want: cli.ErrNoAnswer},
		{name: "ctrl-c", keys: "\x03", want: cli.ErrNoAnswer},
		{name: "ctrl-d", keys: "\x04", want: cli.ErrNoAnswer},
		{name: "end of input", ended: true, want: cli.ErrNoAnswer},
		{name: "panic", panics: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			master, slave := listTerminal(t)
			before := termios(t, slave)
			var in io.Reader = slave
			if c.ended {
				in = strings.NewReader("")
			}
			var out io.Writer = slave
			raw := false
			// The keys are typed once the list shows, as a person does.
			typed := false
			out = writer(func() {
				if termios(t, slave).Lflag&unix.ICANON == 0 {
					raw = true
				}
				if c.panics {
					panic("the first draw")
				}
				if !typed {
					typed = true
					master.WriteString(c.keys)
				}
			})
			var err error
			panicked := func() (panicked bool) {
				defer func() { panicked = recover() != nil }()
				_, err = cli.NewListGuide(slave, in, out).Confirm("Commit these?", true)
				return false
			}()
			if panicked != c.panics || !errors.Is(err, c.want) {
				t.Errorf("panicked %v, err %v", panicked, err)
			}
			if !raw {
				t.Error("the list was drawn outside raw mode")
			}
			if after := termios(t, slave); after != before {
				t.Errorf("termios %+v, want %+v", after, before)
			}
		})
	}
	// A terminal that hung up cannot be asked for its termios.
	t.Run("master closed", func(t *testing.T) {
		master, slave := terminal(t)
		out := writer(func() { master.Close() })
		if _, err := cli.NewListGuide(slave, slave, out).Confirm("Commit these?", true); !errors.Is(err, cli.ErrNoAnswer) {
			t.Errorf("err %v", err)
		}
	})
}

func TestPickerTypeAhead(t *testing.T) {
	master, slave := listTerminal(t)
	t.Setenv("TERM", "xterm")
	g := cli.NewGuide(slave, slave)
	if _, err := master.WriteString("\x1b[B\ry\r"); err != nil {
		t.Fatal(err)
	}
	platform, err := g.Choose("Platform", "local", "why", "local", "github")
	if err != nil || platform != "github" {
		t.Fatalf("%q, %v", platform, err)
	}
	if yes, err := g.Confirm("Commit these?", false); err != nil || !yes {
		t.Fatalf("%v, %v", yes, err)
	}
}

func TestPickerOnlyOnATerminal(t *testing.T) {
	for _, c := range []struct {
		name, term        string
		stdinTTY, outTerm bool
	}{
		{name: "buffers", term: "xterm"},
		{name: "stdout not a terminal", term: "xterm", stdinTTY: true},
		{name: "TERM empty", stdinTTY: true, outTerm: true},
		{name: "TERM dumb", term: "dumb", stdinTTY: true, outTerm: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("TERM", c.term)
			master, slave := terminal(t)
			var stdin io.Reader = strings.NewReader("github\n")
			if c.stdinTTY {
				stdin = slave
				// An echo is written when the tty gets to it: it could land in the
				// middle of what the guide prints.
				quiet := termios(t, slave)
				quiet.Lflag &^= unix.ECHO
				if err := unix.IoctlSetTermios(int(slave.Fd()), unix.TCSETS, &quiet); err != nil {
					t.Fatal(err)
				}
				if _, err := master.WriteString("github\n"); err != nil {
					t.Fatal(err)
				}
			}
			var buf bytes.Buffer
			var stdout io.Writer = &buf
			screen := make(chan string)
			if c.outTerm {
				stdout = slave
				go func() {
					all, _ := io.ReadAll(master) // ends when the slave is closed
					screen <- string(all)
				}()
			}
			got, err := cli.NewGuide(stdin, stdout).Choose("Platform", "local", "why", "local", "github")
			if err != nil || got != "github" {
				t.Fatalf("%q, %v", got, err)
			}
			shown := buf.String()
			if c.outTerm {
				slave.Close()
				shown = strings.ReplaceAll(<-screen, "\r", "")
			}
			if want := "why\nPlatform local|github [local]: "; !strings.HasSuffix(shown, want) || strings.Contains(shown, "\x1b") {
				t.Errorf("shown %q, want the typed prompt %q", shown, want)
			}
		})
	}
}

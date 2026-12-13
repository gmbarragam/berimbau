package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"berimbau/internal/flow"
	"berimbau/internal/flow/flowtest"
)

// terminal is a pseudo-terminal: the test types into master, berimbau reads slave.
func terminal(t *testing.T) (master, slave *os.File) {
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

func TestUpdateAsksOnATerminal(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	master, slave := terminal(t)
	p.in = slave
	tree := flow.Short(flowtest.FakeTree(plainSteps))

	master.WriteString("n\n")
	out, errOut, code := p.run("update")
	if code != 0 || !strings.Contains(out, "publish flow "+tree+"? [y/N] ") || !strings.HasSuffix(out, "declined: nothing changed\n") || p.pages() != 0 {
		t.Fatalf("update answered n: exit %d, %d pages\nstdout %s\nstderr %s", code, p.pages(), out, errOut)
	}
	master.WriteString("y\n")
	if out, errOut, code := p.run("update"); code != 0 || !strings.HasSuffix(out, "flow "+tree+" is active ("+lastEvent(t, p)+")\n") {
		t.Fatalf("update answered y: exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
}

// TestInboxInteractiveRefusals: -i needs a person on a terminal and writes nothing
// when it refuses.
func TestInboxInteractiveRefusals(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	p.run("add", "--no-take", "a card")
	before := p.pages()
	const noTerminal = "berimbau inbox: inbox -i needs a terminal on stdin and stdout; run `berimbau inbox` for the list\n"
	refused := func(name, want string, args ...string) {
		t.Helper()
		out, errOut, code := p.run(args...)
		if code != 1 || out != "" || errOut != want || p.pages() != before {
			t.Errorf("%s: exit %d, %d new pages, stdout %q, stderr %q", name, code, p.pages()-before, out, errOut)
		}
	}
	refused("buffer stdin", noTerminal, "inbox", "-i")
	_, slave := terminal(t)
	p.in = slave
	refused("buffer stdout", noTerminal, "inbox", "--interactive")
	refused("--json", "berimbau inbox: inbox -i has no --json\n", "inbox", "-i", "--json")
	t.Setenv("BERIMBAU_CONTRACT", "1")
	refused("in an agent", "berimbau inbox: people commands cannot run inside an agent or a check\n", "inbox", "-i")
}

func lastEvent(t *testing.T, p *project) string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(p.root, ".berimbau", "store", "pages", "board", "events"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("board events %v, %v", entries, err)
	}
	return strings.TrimSuffix(entries[0].Name(), ".md")
}

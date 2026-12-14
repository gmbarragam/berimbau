package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// boardWorld is a board whose boards.toml entry names other.toml (machine "laptop") while the
// machine's config.toml says "pc". Both read the same file store unless a test says otherwise.
type boardWorld struct {
	*repo
	machine, other, boards, store string
}

func newBoardWorld(t *testing.T) *boardWorld {
	t.Helper()
	r := newRepo(t)
	xdg := t.TempDir()
	dir := filepath.Join(xdg, "berimbau")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	w := &boardWorld{repo: r, machine: filepath.Join(dir, "config.toml"), boards: filepath.Join(dir, "boards.toml"),
		other: filepath.Join(t.TempDir(), "other.toml"), store: t.TempDir()}
	w.config(w.machine, "pc", w.store)
	w.config(w.other, "laptop", w.store)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("BERIMBAU_CONFIG", w.machine)
	r.ok("init", "--runner", "none")
	r.commit("board")
	r.ok("update", "--yes")
	return w
}

func (w *boardWorld) config(path, machine, store string) {
	w.t.Helper()
	write(w.t, path, "identity = \"github:ana\"\nmachine = \""+machine+"\"\n[store]\nkind = \"file\"\nroot = \""+store+"\"\n", 0o644)
}

// register gives the board the other.toml config.
func (w *boardWorld) register() {
	w.t.Helper()
	reg := registry(w.t)
	if _, err := reg.Add(w.root); err != nil {
		w.t.Fatal(err)
	}
	for i := range reg.Boards {
		reg.Boards[i].Config = w.other
	}
	if err := reg.Save(); err != nil {
		w.t.Fatal(err)
	}
}

// taken makes a card and takes it from the working directory, and returns who took it.
func (w *boardWorld) taken(title string) (machine, checkout string) {
	w.t.Helper()
	var n struct{ ID string }
	if err := json.Unmarshal([]byte(w.ok("add", "--no-take", title, "--json")), &n); err != nil || n.ID == "" {
		w.t.Fatalf("new --json: %v", err)
	}
	w.ok("take", n.ID)
	var c struct {
		Consent struct{ Machine, Checkout string }
	}
	if err := json.Unmarshal([]byte(w.ok("card", n.ID, "--json")), &c); err != nil {
		w.t.Fatal(err)
	}
	return c.Consent.Machine, c.Consent.Checkout
}

// checkoutOf is the checkout BERIMBAU_CONFIG=path records for this project.
func (w *boardWorld) checkoutOf(path, machine string) string {
	w.t.Helper()
	w.t.Setenv("BERIMBAU_CONFIG", path)
	m, c := w.taken("probe " + machine)
	if m != machine || c == "" {
		w.t.Fatalf("with %s: machine %q checkout %q", path, m, c)
	}
	return c
}

func TestTakeInRegisteredBoardUsesItsConfig(t *testing.T) {
	w := newBoardWorld(t)
	w.register()
	wantLaptop, wantPC := w.checkoutOf(w.other, "laptop"), w.checkoutOf(w.machine, "pc")
	if wantLaptop == wantPC {
		t.Fatalf("both configs give checkout %s", wantPC)
	}
	t.Setenv("BERIMBAU_CONFIG", "")
	if m, c := w.taken("in the board"); m != "laptop" || c != wantLaptop {
		t.Fatalf("machine %q checkout %q, want laptop %s", m, c, wantLaptop)
	}
}

func TestTakeWithEnvConfigIgnoresBoardsConfig(t *testing.T) {
	w := newBoardWorld(t)
	w.register()
	want := w.checkoutOf(w.machine, "pc")
	if m, c := w.taken("env wins"); m != "pc" || c != want {
		t.Fatalf("machine %q checkout %q, want pc %s", m, c, want)
	}
}

func TestTakeInUnregisteredProjectUsesMachineConfig(t *testing.T) {
	w := newBoardWorld(t)
	w.register()
	reg := registry(t)
	reg.Boards[0].Path = filepath.Join(t.TempDir(), "elsewhere")
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	want := w.checkoutOf(w.machine, "pc")
	t.Setenv("BERIMBAU_CONFIG", "")
	if m, c := w.taken("not registered"); m != "pc" || c != want {
		t.Fatalf("machine %q checkout %q, want pc %s", m, c, want)
	}
}

func TestBoardWithoutConfigKeyUsesMachineConfig(t *testing.T) {
	w := newBoardWorld(t) // init registered the board with no config
	t.Setenv("BERIMBAU_CONFIG", "")
	if m, _ := w.taken("no config key"); m != "pc" {
		t.Fatalf("machine %q, want pc", m)
	}
}

func TestBoardConfigThroughSymlink(t *testing.T) {
	w := newBoardWorld(t)
	w.register()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(w.root, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(link)
	t.Setenv("BERIMBAU_CONFIG", "")
	if m, _ := w.taken("through a link"); m != "laptop" {
		t.Fatalf("machine %q, want laptop", m)
	}
}

func TestBoardConfigBadBoardsFile(t *testing.T) {
	w := newBoardWorld(t)
	write(t, w.boards, "bogus = 1\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", "")
	_, errOut, code := w.run("status")
	if code == 0 || !strings.Contains(errOut, "boards.toml") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
}

func TestBoardConfigMissingBoardsFile(t *testing.T) {
	w := newBoardWorld(t)
	if err := os.Remove(w.boards); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_CONFIG", "")
	if m, _ := w.taken("no registry"); m != "pc" {
		t.Fatalf("machine %q, want pc", m)
	}
}

func TestStatusInBoardReadsBoardsStore(t *testing.T) {
	w := newBoardWorld(t)
	w.ok("add", "--no-take", "machine card")
	boardStore := t.TempDir()
	w.config(w.other, "laptop", boardStore)
	w.register()
	t.Setenv("BERIMBAU_CONFIG", w.other)
	w.ok("update", "--yes") // the board's store has no flow of its own yet
	var n struct{ ID string }
	if err := json.Unmarshal([]byte(w.ok("add", "--no-take", "board card", "--json")), &n); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BERIMBAU_CONFIG", "")
	if out := w.ok("status"); !strings.Contains(out, "board card") || strings.Contains(out, "machine card") {
		t.Fatalf("status:\n%s", out)
	}
	if out := w.ok("report", n.ID); !strings.Contains(out, "board card") {
		t.Fatalf("report:\n%s", out)
	}
	w.ok("graph", "--card", n.ID)
}

package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/boards"
)

// neighbour is board a (identity set, one card) and board b, registered with a config of
// its own that has no identity, with a gh on PATH that logs its calls. The working
// directory is a.
func neighbour(t *testing.T) (a, b *repo, bcfg, log string) {
	t.Helper()
	a = newRepo(t)
	a.ok("init", "--runner", "none")
	a.publish()
	a.ok("add", "--no-take", "card in a")
	b = another(t)
	b.ok("init", "--runner", "none")
	bcfg = filepath.Join(t.TempDir(), "b.toml")
	write(t, bcfg, "machine = \"laptop\"\n", 0o644)
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, "[[board]]\npath = \""+a.root+"\"\n\n[[board]]\npath = \""+b.root+"\"\nconfig = \""+bcfg+"\"\n", 0o644)
	log = filepath.Join(t.TempDir(), "gh.log")
	fakeGH(t, "echo \"$@\" >> "+log+"\necho bob\n")
	t.Chdir(a.root)
	return a, b, bcfg, log
}

func unchanged(t *testing.T, cfg, log string) {
	t.Helper()
	if data, _ := os.ReadFile(cfg); string(data) != "machine = \"laptop\"\n" {
		t.Fatalf("neighbour config changed:\n%s", data)
	}
	if _, err := os.Stat(log); err == nil {
		calls, _ := os.ReadFile(log)
		t.Fatalf("gh was called: %q", calls)
	}
}

func TestMachineCountDoesNotFillNeighbourIdentity(t *testing.T) {
	a, _, bcfg, log := neighbour(t)
	a.run("tick")
	unchanged(t, bcfg, log)
}

func TestMachineCountNeighbourWithoutIdentityWarns(t *testing.T) {
	a, _, bcfg, log := neighbour(t)
	_, errOut, code := a.run("tick")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if !strings.Contains(errOut, "could not count the other boards") || !strings.Contains(errOut, bcfg) ||
		!strings.Contains(errOut, `add identity = "github:<login>"`) {
		t.Fatalf("stderr:\n%s", errOut)
	}
	unchanged(t, bcfg, log)
}

func TestStatusAllDoesNotFillNeighbourIdentity(t *testing.T) {
	a, b, bcfg, log := neighbour(t)
	out, _, code := a.run("status", "--all", "--json")
	if code != 1 {
		t.Fatalf("exit %d, want 1 for a board that does not load", code)
	}
	var s allStatus
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(s.Boards) != 2 || len(s.Boards[0].Cards) != 1 || s.Boards[1].Path != b.root ||
		!strings.Contains(s.Boards[1].Error, "identity") {
		t.Fatalf("%+v", s)
	}
	unchanged(t, bcfg, log)

	out, _, code = a.run("inbox", "--all")
	if code != 1 || !strings.Contains(out, b.root+": error:") || !strings.Contains(out, "needs_take") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	unchanged(t, bcfg, log)
}

func TestNeighbourWithIdentityCountsWithoutGh(t *testing.T) {
	a, _, bcfg, log := neighbour(t)
	write(t, bcfg, "identity = \"github:bob\"\nmachine = \"laptop\"\n", 0o644)
	_, errOut, code := a.run("tick")
	if code != 0 || strings.Contains(errOut, "could not count") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("gh was called")
	}
}

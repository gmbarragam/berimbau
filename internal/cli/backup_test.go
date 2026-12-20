package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berimbau/internal/backup"
	"berimbau/internal/boards"
)

// TestRestoreCommand: the cards come back into an emptied board, which is then registered
// and paused, with its other settings kept.
func TestRestoreCommand(t *testing.T) {
	p, team, registry := copyWorld(t)
	p.ok(&struct{}{}, "update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "first card")
	file := filepath.Join(t.TempDir(), "b.berimbau")
	stdout, stderr, code := p.run("backup", file)
	if code != 0 || stdout != "backed up 1 cards, 2 events: "+file+"\n" {
		t.Fatalf("backup: exit %d\n%s%s", code, stdout, stderr)
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v, %v; want it readable by its owner only", info, err)
	}
	if _, stderr, code := p.run("backup", file); code != 1 || !strings.Contains(stderr, "never replaces a file") {
		t.Errorf("backup over a file: exit %d, %q", code, stderr)
	}

	for _, entry := range []string{"", "[[board]]\npath = \"" + p.root + "\"\nmax_wip = 2\n"} {
		write(t, registry, entry, 0o644)
		if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", "store")); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", "runs")); err != nil {
			t.Fatal(err)
		}
		stdout, stderr, code = p.run("restore", file)
		if code != 0 || !strings.HasPrefix(stdout, "restored 2 events, 0 already there\nthe board is paused.") {
			t.Fatalf("restore: exit %d\n%s%s", code, stdout, stderr)
		}
		reg, err := boards.Load(registry)
		if err != nil {
			t.Fatal(err)
		}
		if b, ok := reg.Find(p.root); !ok || !b.Paused || (entry != "") != (b.MaxWIP == 2) {
			t.Errorf("registered %v: %+v", ok, b)
		}
		if stdout, _, _ := p.run("status"); !strings.Contains(stdout, "first card") {
			t.Errorf("status after restore:\n%s", stdout)
		}
	}

	t.Setenv("BERIMBAU_CONTRACT", "1")
	for _, command := range []string{"backup", "restore"} {
		if _, stderr, code := p.run(command, team); code != 1 || !strings.Contains(stderr, "inside an agent or a check") {
			t.Errorf("%s in an agent: exit %d, %q", command, code, stderr)
		}
	}
}

// TestRestoreAfterTheStoreIsLost: on the same machine the cache still has the lost events,
// and pages written over them would read as tampered. Moving the folder restore names
// away is enough.
func TestRestoreAfterTheStoreIsLost(t *testing.T) {
	p, _, _ := copyWorld(t)
	p.ok(&struct{}{}, "update", "--yes")
	var c card
	p.ok(&c, "add", "--no-take", "first card")
	file := filepath.Join(t.TempDir(), "b.berimbau")
	if _, stderr, code := p.run("backup", file); code != 0 {
		t.Fatal(stderr)
	}
	if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", "store")); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := p.run("restore", file)
	caches, _ := filepath.Glob(filepath.Join(p.root, ".berimbau", "runs", "cache", "*"))
	if code != 1 || len(caches) != 1 || !strings.Contains(stderr, "2 events are gone") || !strings.Contains(stderr, "move "+caches[0]+" away") || p.pages() != 0 {
		t.Fatalf("exit %d, %q; %d pages, caches %v", code, stderr, p.pages(), caches)
	}
	if err := os.Rename(caches[0], filepath.Join(t.TempDir(), "aside")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := p.run("restore", file); code != 0 {
		t.Fatal(stderr)
	}
	if stdout, stderr, _ := p.run("card", c.ID); !strings.Contains(stdout, "first card") || strings.Contains(stdout+stderr, "tampered") {
		t.Errorf("the restored card:\n%s%s", stdout, stderr)
	}
}

// TestRestoreSaysHowToGoOnWithARunningCard: take alone is refused for one.
func TestRestoreSaysHowToGoOnWithARunningCard(t *testing.T) {
	p, _, _ := copyWorld(t)
	p.ok(&struct{}{}, "update", "--yes")
	file := filepath.Join(t.TempDir(), "b.berimbau")
	if _, stderr, code := p.run("backup", file); code != 0 {
		t.Fatal(stderr)
	}
	in, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	f, err := backup.Read(in)
	if err != nil {
		t.Fatal(err)
	}
	f.Running = []string{"01running"}
	var data bytes.Buffer
	if err := backup.Write(&data, f); err != nil {
		t.Fatal(err)
	}
	write(t, file, data.String(), 0o600)
	for _, dir := range []string{"store", "runs"} {
		if err := os.RemoveAll(filepath.Join(p.root, ".berimbau", dir)); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := p.run("restore", file)
	if code != 0 || !strings.Contains(stdout, "berimbau stop <card> before its take: 01running") {
		t.Errorf("exit %d\n%s%s", code, stdout, stderr)
	}
}

// TestRestoreOfABadFileWritesNothing: neither the board nor boards.toml changes.
func TestRestoreOfABadFileWritesNothing(t *testing.T) {
	p, notABackup, registry := copyWorld(t)
	write(t, registry, "", 0o644)
	before := p.pages()
	_, stderr, code := p.run("restore", notABackup)
	if code != 1 || !strings.Contains(stderr, "not a whole berimbau backup") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	if data, err := os.ReadFile(registry); err != nil || len(data) != 0 || p.pages() != before {
		t.Errorf("boards.toml %q, %v; %d pages, %d before", data, err, p.pages(), before)
	}
}

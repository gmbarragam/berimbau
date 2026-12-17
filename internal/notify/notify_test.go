package notify_test

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/config"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/notify"
)

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// idAt mints an id at t.
func idAt(t time.Time) string { return ids.NewGen(idstest.NewFakeClock(t), rand.Reader).New("") }

func TestCursorWindow(t *testing.T) {
	var c notify.Cursor
	early := idAt(t0.Add(-30 * time.Hour))
	if !c.Due(early) {
		t.Fatal("with no high-water id, every event is due")
	}
	c.Mark(early)
	hw := idAt(t0)
	c.Mark(hw)
	behind, tooOld := idAt(t0.Add(-23*time.Hour)), idAt(t0.Add(-25*time.Hour))
	switch {
	case c.HighWater != hw:
		t.Errorf("high water %s, want %s", c.HighWater, hw)
	case !slices.Equal(c.Delivered, []string{hw}):
		t.Errorf("delivered %v: the id 30 h behind the high water should be forgotten", c.Delivered)
	case c.Due(hw):
		t.Error("a delivered id is due again")
	case !c.Due(behind):
		t.Error("an id 23 h behind the high water is not due")
	case c.Due(tooOld):
		t.Error("an id 25 h behind the high water is due")
	}
	c.Mark(behind)
	if c.HighWater != hw || c.Due(behind) || len(c.Delivered) != 2 {
		t.Errorf("after marking an id behind the high water: %+v", c)
	}
}

func TestCursorDueAtTheFloor(t *testing.T) {
	c := notify.Cursor{HighWater: idAt(t0)}
	if c.Due(ids.Last(t0.Add(-notify.Window))) {
		t.Error("the id at the floor is due")
	}
	if !c.Due(idAt(t0.Add(-notify.Window + time.Millisecond))) {
		t.Error("an id just above the floor is not due")
	}
}

func TestReadFailures(t *testing.T) {
	for name, setup := range map[string]func(path string){
		"directory": func(p string) { os.MkdirAll(p, 0o755) },
		"bad json":  func(p string) { os.WriteFile(p, []byte("{not json"), 0o600) },
		"empty":     func(p string) { os.WriteFile(p, nil, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "cursor.json")
			setup(path)
			c, found, err := notify.Read(dir)
			if err == nil || found || c.HighWater != "" || c.Delivered != nil {
				t.Fatalf("Read = %+v, %v, %v", c, found, err)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name %s", err, path)
			}
		})
	}
}

func TestEnvPassesOnlyNamedVariables(t *testing.T) {
	t.Setenv("PATH", "/p")
	t.Setenv("HOME", "/h")
	t.Setenv("NOTIFY_T_A", "a")
	t.Setenv("BERIMBAU_NOTIFIER", "x")
	os.Unsetenv("NOTIFY_T_B")
	n := config.Notifier{Name: "desk", Env: []string{"NOTIFY_T_A", "NOTIFY_T_B", "NOTIFY_T_A", "PATH", "BERIMBAU_NOTIFIER", "HOME"}}
	if got, want := notify.Env(n, "/proj"), []string{"PATH=/p", "HOME=/h", "BERIMBAU_NOTIFIER=desk", "BERIMBAU_PROJECT=/proj", "NOTIFY_T_A=a"}; !slices.Equal(got, want) {
		t.Errorf("Env = %v, want %v", got, want)
	}
	n.Env = nil
	if got, want := notify.Env(n, "/proj"), []string{"PATH=/p", "HOME=/h", "BERIMBAU_NOTIFIER=desk", "BERIMBAU_PROJECT=/proj"}; !slices.Equal(got, want) {
		t.Errorf("Env = %v, want %v", got, want)
	}
}

// TestNotifierProjectVariableIsTheBoards: a pass may start in a process that has
// another board's BERIMBAU_PROJECT, and listing the name must not pass that one on.
func TestNotifierProjectVariableIsTheBoards(t *testing.T) {
	t.Setenv("BERIMBAU_PROJECT", "/elsewhere")
	n := config.Notifier{Name: "desk", Env: []string{"BERIMBAU_PROJECT"}}
	var got []string
	for _, v := range notify.Env(n, "/p") {
		if strings.HasPrefix(v, "BERIMBAU_PROJECT=") {
			got = append(got, v)
		}
	}
	if want := []string{"BERIMBAU_PROJECT=/p"}; !slices.Equal(got, want) {
		t.Fatalf("Env has %v, want %v", got, want)
	}
}

func TestNotifierMissingProjectDirFails(t *testing.T) {
	out := filepath.Join(t.TempDir(), "ran")
	n := config.Notifier{Name: "desk", Argv: []string{"/bin/sh", "-c", `: > "$0"`, out}, Timeout: 5 * time.Second}
	if err := notify.Run(n, filepath.Join(t.TempDir(), "gone"), nil); err == nil {
		t.Error("Run in a missing directory succeeded")
	}
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the program ran: %v", err)
	}
}

func TestLogFailureErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(notify.LogPath(dir, "desk"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := notify.LogFailure(dir, "desk", t0, "a", errors.New("x"))
	if err == nil || !strings.Contains(err.Error(), notify.LogPath(dir, "desk")) {
		t.Errorf("logging into a directory: %v", err)
	}
}

func TestCursorWriteKeepsMode(t *testing.T) {
	dir := t.TempDir()
	if err := (notify.Cursor{}).Write(dir); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries", len(entries))
	}
	if fi, _ := entries[0].Info(); fi.Mode().Perm() != 0o600 {
		t.Errorf("cursor mode %v, want 0600", fi.Mode().Perm())
	}
}

func TestCursorFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "notify")
	if _, found, err := notify.Read(dir); found || err != nil {
		t.Fatalf("Read with no cursor = %v, %v", found, err)
	}
	var c notify.Cursor
	c.Mark(idAt(t0))
	if err := c.Write(dir); err != nil {
		t.Fatal(err)
	}
	got, found, err := notify.Read(dir)
	if err != nil || !found || got.HighWater != c.HighWater || !slices.Equal(got.Delivered, c.Delivered) {
		t.Fatalf("Read = %+v, %v, %v; want %+v", got, found, err, c)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the write left %d files, want the cursor alone", len(entries))
	}
	if err := notify.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := notify.Remove(dir); err != nil {
		t.Fatalf("removing a missing cursor: %v", err)
	}
	if _, found, _ := notify.Read(dir); found {
		t.Fatal("the cursor is still there")
	}
}

func TestRunGivesStdinAndReportsFailures(t *testing.T) {
	out := filepath.Join(t.TempDir(), "got")
	n := config.Notifier{Name: "desk", Argv: []string{"/bin/sh", "-c", `cat > "$0"`, out}, Timeout: 5 * time.Second}
	dir := t.TempDir()
	if err := notify.Run(n, dir, []byte(`{"notify":1}`)); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(out); string(data) != `{"notify":1}` {
		t.Fatalf("the notifier read %q", data)
	}
	n.Argv = []string{"/bin/sh", "-c", "exit 3"}
	if err := notify.Run(n, dir, nil); err == nil || err.Error() != "exit status 3" {
		t.Fatalf("exit 3: %v", err)
	}
	n.Argv = []string{filepath.Join(t.TempDir(), "gone")}
	if err := notify.Run(n, dir, nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing executable: %v", err)
	}
	n.Argv, n.Timeout = []string{"/bin/sh", "-c", "sleep 60"}, 50*time.Millisecond
	start := time.Now()
	if err := notify.Run(n, dir, nil); err == nil || !strings.Contains(err.Error(), "timed out after 50ms") || time.Since(start) > notify.Grace {
		t.Fatalf("a notifier past its timeout: %v after %s", err, time.Since(start))
	}
}

func TestLogFailureAppendsOneLine(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"a", "b"} {
		if err := notify.LogFailure(dir, "desk", t0, id, errors.New("exit status 1")); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(notify.LogPath(dir, "desk"))
	if want := "2026-12-04T12:00:00Z a exit status 1\n2026-12-04T12:00:00Z b exit status 1\n"; string(data) != want {
		t.Fatalf("log %q, want %q", data, want)
	}
}

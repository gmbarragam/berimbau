package engine_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// TestFoldVersionIsTheBinary: the version is made of the running binary and the file's
// format, so it is the same in one process, and a file of another version (the closed
// file of another build) is ignored and rewritten, which the log's tests show.
func TestFoldVersionIsTheBinary(t *testing.T) {
	got := engine.FoldVersion()
	if len(got) != 16 || got != engine.FoldVersion() || got != engine.VersionOf(engine.BinaryID()) {
		t.Errorf("FoldVersion = %q: want 16 hex digits, the same on every call, made of the binary's identity", got)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	if id := engine.BinaryID(); !strings.Contains(id, exe) || !strings.Contains(id, strconv.FormatInt(fi.Size(), 10)) {
		t.Errorf("the binary's identity %q holds neither its path %q nor its size %d", id, exe, fi.Size())
	}
	for _, other := range []string{exe + " 1 2", exe + " 1 3", exe + "x 1 2"} {
		if engine.VersionOf(other) == engine.VersionOf(exe+" 1 2") && other != exe+" 1 2" {
			t.Errorf("identities %q and %q give one version", other, exe+" 1 2")
		}
	}
}

// TestClosedFileOfOtherBuildIsRewritten: a file made by another binary is read as empty
// and replaced by one of this binary's version.
func TestClosedFileOfOtherBuildIsRewritten(t *testing.T) {
	b := newBench(t, twoSteps, map[string]string{"agents/ok": `true`})
	card := b.newCard("")
	if _, err := engine.Open(b.deps).Cancel(ctx, card.ID, ""); err != nil {
		t.Fatal(err)
	}
	ageTree(t, b.files.Root)
	file := filepath.Join(t.TempDir(), "closed.json")
	stale := `{"fold":"another-build","entries":{"` + card.ID + `":{"card":"` + card.ID + `","check":"x","fold":"another-build","folded":{}}}}`
	if err := os.WriteFile(file, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	d := b.deps
	d.Closed = &eventlog.Closed{Path: file}
	if _, err := engine.Open(d).Status(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(data), "another-build") || !strings.Contains(string(data), engine.FoldVersion()) {
		t.Errorf("the file of another build was kept: %v %s", err, data)
	}
}

func ageTree(t *testing.T, root string) {
	t.Helper()
	at := time.Now().Add(-3 * time.Hour)
	if err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, at, at)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTickSameWithAndWithoutClosedFile: a board with cards in several phases, read and
// ticked with no file, with a cold one and with a warm one, decides and shows the same.
func TestTickSameWithAndWithoutClosedFile(t *testing.T) {
	b := newBench(t, twoSteps, map[string]string{"agents/ok": `echo "$BERIMBAU_STEP" >> "$OUT/ran"`})
	done := b.newCard("")
	b.until(done.ID, "done", is(state.Done))
	cancelled, stopped := b.newCard(""), b.newCard("")
	e := engine.Open(b.deps)
	if _, err := e.Cancel(ctx, cancelled.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Stop(ctx, stopped.ID, "wait"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.New(ctx, "untaken", ""); err != nil {
		t.Fatal(err)
	}
	ageTree(t, b.files.Root)
	file := filepath.Join(t.TempDir(), "closed.json")
	open := func(closed *eventlog.Closed) *engine.Engine {
		d := b.deps
		d.Closed = closed
		return engine.Open(d)
	}
	show := func(e *engine.Engine) string {
		views, err := e.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		inbox, err := e.Inbox(ctx)
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.Tick(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal([]any{views, inbox, res.Cards, res.Warnings, res.Busy})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	want := show(open(nil))
	cold := show(open(&eventlog.Closed{Path: file}))
	data, err := os.ReadFile(file)
	if err != nil || strings.Count(string(data), `"check"`) < 2 {
		t.Fatalf("the cold read wrote no entries: %v %s", err, data)
	}
	warm := show(open(&eventlog.Closed{Path: file}))
	if cold != want || warm != want {
		t.Errorf("without the file:\n%s\ncold:\n%s\nwarm:\n%s", want, cold, warm)
	}
}

package engine_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

// pinnedFoldVersion is FoldVersion for the fold and file format as reviewed.
const pinnedFoldVersion = "c6172a399f5dd8a5"

// TestFoldVersionChangesWithFold: the version is the hash of what the fold makes of a
// fixed history, so a changed fold changes it with no number to bump.
func TestFoldVersionChangesWithFold(t *testing.T) {
	got := engine.FoldVersion()
	if got != pinnedFoldVersion {
		t.Errorf("FoldVersion = %q, pinned %q. The fold, or the file format, changed: review that change, then set pinnedFoldVersion to the new value.", got, pinnedFoldVersion)
	}
	restore := engine.SetFold(func(h eventlog.History) state.Card {
		c := state.Fold(h)
		c.Title += "!"
		return c
	})
	defer restore()
	if changed := engine.FoldVersion(); changed == got {
		t.Errorf("a different fold gives the same version %q", changed)
	}
	restore()
	if engine.FoldVersion() != got {
		t.Errorf("the version is not a function of the fold alone")
	}
}

// TestFixedHistoryHasEveryKind: a card kind the fixed history lacks, or that the fold
// refuses there, could change its meaning with the same FoldVersion, and a closed card
// would keep the old fold.
func TestFixedHistoryHasEveryKind(t *testing.T) {
	h := engine.FixedHistory()
	if c := state.Fold(h); c.Phase != state.Closed || len(c.Warnings) != 0 {
		t.Fatalf("the fixed history no longer folds cleanly to a closed card: %+v", c)
	}
	has := map[event.Kind]bool{}
	for _, r := range h.Records {
		has[r.Kind] = true
	}
	for _, k := range event.Kinds() {
		if !k.Board() && !has[k] {
			t.Errorf("fixedHistory has no %s: add one", k)
		}
	}
}

// TestFoldVersionSeesAStateALaterEventHides: the version covers the fold after each event.
func TestFoldVersionSeesAStateALaterEventHides(t *testing.T) {
	real := engine.FoldVersion()
	defer engine.SetFold(func(h eventlog.History) state.Card {
		c := state.Fold(h)
		c.Steers = nil // a closed card of the fixed history has none
		return c
	})()
	if engine.FoldVersion() == real {
		t.Error("a fold that drops the pending steers has the same version")
	}
}

// TestClosedFileOfOtherFoldIsRewritten: a file made by another fold is read as empty and
// replaced by one of this fold's version.
func TestClosedFileOfOtherFoldIsRewritten(t *testing.T) {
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
		t.Errorf("the file of another fold was kept: %v %s", err, data)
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

// TestTickSameWithAndWithoutClosedFile: a board with cards done, cancelled, stopped, not
// taken, at a gate, asking for a human and failed, read and ticked with no file, with a
// cold one and with a warm one, decides and shows the same.
func TestTickSameWithAndWithoutClosedFile(t *testing.T) {
	b := newBench(t, gated, map[string]string{
		"agents/work": `grep -q ask-human "$BERIMBAU_CARD" && exit 76; grep -q always-fails "$BERIMBAU_CARD" && exit 1; exit 0`,
		"agents/ship": `exit 0`,
	})
	done := b.until(b.newCard("").ID, "the gate", atGate)
	if _, err := b.engine().Approve(ctx, done.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.until(done.ID, "done", is(state.Done))
	b.until(b.newCard("").ID, "the gate", atGate)
	b.until(b.newCard("ask-human").ID, "a park", quiet)
	b.until(b.newCard("always-fails").ID, "a failure", quiet)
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

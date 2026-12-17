package engine_test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/config"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/notify"
)

// delivered is one JSON object a notifier read on stdin.
type delivered struct {
	Notify   int
	Notifier string
	Why      string
	Card     *struct{ ID, Title, Step, Status, Reason string }
	Event    event.Event
	Author   string
	Text     map[string]string
	Board    string
}

// notifier is a notifier that appends what it reads to OUT/<name>, one line per
// event, with the bench's defaults: about me, self false, every kind unless given.
func (b *bench) notifier(name string, kinds ...event.Kind) config.Notifier {
	b.t.Helper()
	return b.script(name, fmt.Sprintf("cat >> '%s'\necho >> '%[1]s'", filepath.Join(b.out, name)), kinds...)
}

// script is a notifier that runs body.
func (b *bench) script(name, body string, kinds ...event.Kind) config.Notifier {
	b.t.Helper()
	path := filepath.Join(b.t.TempDir(), name)
	write(b.t, path, "#!/bin/sh\n"+body+"\n")
	if err := os.Chmod(path, 0o755); err != nil {
		b.t.Fatal(err)
	}
	return config.Notifier{Name: name, Argv: []string{path}, Kinds: kinds, About: "me", Timeout: 5 * time.Second}
}

// pass is one notifier pass in the checkout d, through b.hook; it fails on an error.
func (b *bench) pass(d engine.Deps) []string {
	b.t.Helper()
	e := engine.Open(d)
	if b.hook != nil {
		engine.SetHook(e, b.hook)
	}
	warnings, err := e.Notify(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	return warnings
}

// got is what the notifier name has read so far.
func (b *bench) got(name string) []delivered {
	b.t.Helper()
	var out []delivered
	for line := range strings.Lines(b.read(name)) {
		var d delivered
		if err := json.Unmarshal([]byte(line), &d); err != nil {
			b.t.Fatalf("%s read %q: %v", name, line, err)
		}
		out = append(out, d)
	}
	return out
}

func kindsOf(ds []delivered) []event.Kind {
	var out []event.Kind
	for _, d := range ds {
		out = append(out, d.Event.Kind)
	}
	return out
}

// TestNotifierGetsAGateParkOnce: the park reaches ana's notifier on the pass after
// the tick that wrote it, and no pass after that delivers it again.
func TestNotifierGetsAGateParkOnce(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	b.deps.Config.Notifiers = []config.Notifier{b.notifier("desk", event.Parked)}
	b.pass(b.deps)
	c := b.newCard("")
	for ticks, end := 0, time.Now().Add(20*time.Second); ticks < 3; {
		b.tick()
		if w := b.pass(b.deps); len(w) > 0 {
			t.Fatalf("warnings: %v", w)
		}
		if atGate(b.view(c.ID).Card) {
			ticks++
		}
		if time.Now().After(end) {
			t.Fatalf("the card never parked at the gate: %+v", b.view(c.ID).Card)
		}
	}
	got := b.got("desk")
	if len(got) != 1 {
		t.Fatalf("desk got %d events, want the park once: %+v", len(got), got)
	}
	d := got[0]
	if d.Notify != 1 || d.Notifier != "desk" || d.Why != "gate_owner" || d.Event.Kind != event.Parked || d.Event.Card != c.ID ||
		d.Card == nil || d.Card.ID != c.ID || d.Card.Status != "awaiting_human" || d.Card.Reason != "gate" || d.Author != "github:ana" {
		t.Fatalf("desk got %+v", d)
	}
}

// TestNotifierFilters: self, kinds and about.
func TestNotifierFilters(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	bob := b.as("github:bob", b.checkout())
	b.deps.Config.Notifiers = []config.Notifier{b.notifier("ana-gates", event.Parked, event.Approved), b.notifier("ana-self", event.Approved)}
	b.deps.Config.Notifiers[1].Self = true
	bob.Config.Notifiers = []config.Notifier{b.notifier("bob-me"), b.notifier("bob-all", event.Approved)}
	bob.Config.Notifiers[1].About = "all"
	b.pass(b.deps)
	b.pass(bob)

	c := b.until(b.newCard("").ID, "the gate", atGate)
	if _, err := b.engine().Approve(ctx, c.ID, "fine"); err != nil {
		t.Fatal(err)
	}
	b.pass(b.deps)
	b.pass(bob)

	if got := kindsOf(b.got("ana-gates")); !slices.Equal(got, []event.Kind{event.Parked}) {
		t.Errorf("ana-gates got %v: want the park, and not her own approve (self = false)", got)
	}
	self := b.got("ana-self")
	if len(self) != 1 || self[0].Event.Kind != event.Approved || self[0].Why != "owner" || self[0].Text["note"] != "fine" {
		t.Errorf("ana-self got %+v, want her approve (self = true) about her card", self)
	}
	if got := b.got("bob-me"); len(got) != 0 {
		t.Errorf("bob-me got %v: nothing on ana's card is about bob", kindsOf(got))
	}
	all := b.got("bob-all")
	if len(all) != 1 || all[0].Event.Kind != event.Approved || all[0].Why != "all" {
		t.Errorf("bob-all got %+v, want ana's approve, about all", all)
	}
}

// TestNotifierFailuresAreLoggedNotRetried: a notifier that exits 1 and one that
// sleeps past its timeout each leave one log line and one warning; the slow one's
// group is killed, and the next pass retries neither.
func TestNotifierFailuresAreLoggedNotRetried(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	fails := b.script("fails", "exit 1", event.CardCreated)
	slow := b.script("slow", fmt.Sprintf(`echo $$ > '%s'
trap '' TERM
sleep 60 &
echo $! > '%s'
sleep 60`, filepath.Join(b.out, "pgid"), filepath.Join(b.out, "child")), event.CardCreated)
	// The timeout drives the test, so the shell needs room to set its trap and write
	// both pids on a loaded machine.
	slow.Timeout = 2 * time.Second
	fails.Self, slow.Self = true, true
	b.deps.Config.Notifiers = []config.Notifier{fails, slow}
	b.pass(b.deps)

	c := b.untaken()
	warnings := b.pass(b.deps)
	logs := filepath.Join(b.root, ".berimbau", "runs", "notify")
	want := []string{
		fmt.Sprintf("notifier fails: event %s: exit status 1 (see %s)", c.ID, filepath.Join(logs, "fails.log")),
		fmt.Sprintf("notifier slow: event %s: timed out after 2s (see %s)", c.ID, filepath.Join(logs, "slow.log")),
	}
	if !slices.Equal(warnings, want) {
		t.Fatalf("warnings %q, want %q", warnings, want)
	}
	pgid, _ := strconv.Atoi(strings.TrimSpace(b.read("pgid")))
	child, _ := strconv.Atoi(strings.TrimSpace(b.read("child")))
	if pgid <= 1 || child <= 1 {
		t.Fatalf("the slow notifier never wrote its pids: pgid %d, child %d", pgid, child)
	}
	// KILL is asynchronous, and the grandchild is reaped by whoever inherits it, so
	// the group may outlast the pass for a moment.
	if !eventually(t, fmt.Sprintf("the slow notifier's group %d to be gone", pgid), func() bool { return !sys.GroupAlive(pgid) }) {
		sys.SignalGroup(pgid, syscall.SIGKILL)
	}
	if _, alive := sys.Token(child); alive {
		t.Errorf("the slow notifier's child %d outlived its timeout", child)
	}
	if w := b.pass(b.deps); len(w) != 0 {
		t.Fatalf("a second pass retried: %v", w)
	}
	for _, name := range []string{"fails", "slow"} {
		data, err := os.ReadFile(filepath.Join(logs, name+".log"))
		if lines := strings.Split(strings.TrimSpace(string(data)), "\n"); err != nil || len(lines) != 1 || !strings.Contains(lines[0], " "+c.ID+" ") {
			t.Errorf("%s.log = %q, %v; want one line naming the event", name, data, err)
		}
	}
}

// TestNotifierCrashNeverDeliversTwice: the cursor is written before the notifier
// runs, so a crash before it loses the event and a crash after it does not repeat it.
func TestNotifierCrashNeverDeliversTwice(t *testing.T) {
	t.Parallel()
	for point, want := range map[string]int{"before notifier exec": 0, "after notifier exec": 1} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
			n := b.notifier("desk", event.CardCreated)
			n.Self = true
			b.deps.Config.Notifiers = []config.Notifier{n}
			b.pass(b.deps)
			b.untaken()

			crashed := false
			b.hook = func(p string) {
				if p == point && !crashed {
					crashed = true
					panic("crash at " + p)
				}
			}
			func() {
				defer func() { recover() }()
				b.pass(b.deps)
			}()
			if !crashed {
				t.Fatalf("the pass never reached %q", point)
			}
			b.hook = nil
			b.pass(b.deps)
			b.pass(b.deps)
			if got := len(b.got("desk")); got != want {
				t.Fatalf("a crash %s: %d deliveries, want %d", point, got, want)
			}
		})
	}
}

// TestNotifierFirstPassDeliversNothing: turning a notifier on in a checkout with a
// history never replays it; what comes after is delivered.
func TestNotifierFirstPassDeliversNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	old := b.until(b.newCard("").ID, "the gate", atGate)
	b.untaken()

	n := b.notifier("desk")
	n.Self, n.About = true, "all"
	b.deps.Config.Notifiers = []config.Notifier{n}
	b.pass(b.deps)
	b.pass(b.deps)
	if got := b.got("desk"); len(got) != 0 {
		t.Fatalf("the first passes delivered %v", kindsOf(got))
	}
	if _, err := b.engine().Approve(ctx, old.ID, ""); err != nil {
		t.Fatal(err)
	}
	b.pass(b.deps)
	if got := kindsOf(b.got("desk")); !slices.Equal(got, []event.Kind{event.Approved}) {
		t.Fatalf("after the first pass, desk got %v, want the approve", got)
	}
}

// TestNotifierDeliversAnEventFromASlowClock: bob's clock is an hour behind, so his
// event's id sorts below the high-water id; the window still delivers it.
func TestNotifierDeliversAnEventFromASlowClock(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	n := b.notifier("desk", event.CardCreated)
	n.About = "all"
	b.deps.Config.Notifiers = []config.Notifier{n}
	b.pass(b.deps)
	b.untaken()
	b.pass(b.deps)

	slow := idstest.NewFakeClock(time.Now().Add(-time.Hour))
	bob := b.as("github:bob", b.deps)
	bob.IDs, bob.Clock = ids.NewGen(slow, rand.Reader), slow
	// Written with the log: Engine.New would mint past every id it lists. A checkout
	// that listed before the other writes landed still adds below them.
	l := &eventlog.Log{Pages: bob.Pages, IDs: bob.IDs, Clock: bob.Clock, Actor: bob.Actor, Engine: engine.Version, Flow: "f0"}
	first := bob.Board.Steps[0]
	late := l.NewEvent("", "", event.CardCreated, first.ID, nil, event.CardCreatedData{Step: first.ID, StepOwner: first.Owner, Role: first.Role},
		map[string]string{"title": "from a slow clock"})
	if err := l.Append(ctx, late); err != nil {
		t.Fatal(err)
	}
	cur, found, err := notify.Read(filepath.Join(b.root, ".berimbau", "runs", "notify"))
	if err != nil || !found || late.ID >= cur.HighWater {
		t.Fatalf("bob's id %s should sort below the high-water id %s (%v, %v)", late.ID, cur.HighWater, found, err)
	}
	b.pass(b.deps)
	got := b.got("desk")
	if len(got) != 1 || got[0].Event.ID != late.ID || got[0].Author != "github:bob" {
		t.Fatalf("desk got %+v, want bob's card_created", got)
	}
}

// boardRecorder is a notifier that appends three lines to out per event: its stdin,
// $BERIMBAU_PROJECT and its working directory.
func (b *bench) boardRecorder(out string) config.Notifier {
	b.t.Helper()
	n := b.script("board", fmt.Sprintf("cat >> '%s'\necho >> '%[1]s'\necho \"$BERIMBAU_PROJECT\" >> '%[1]s'\npwd -P >> '%[1]s'", out), event.CardCreated, event.FlowBehind)
	n.Self = true
	return n
}

// told is one record of boardRecorder.
type told struct {
	delivered
	variable, dir string
}

func records(t *testing.T, out string) []told {
	t.Helper()
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines)%3 != 0 {
		t.Fatalf("%s holds %d lines, not three per record: %q", out, len(lines), data)
	}
	var got []told
	for r := range slices.Chunk(lines, 3) {
		rec := told{variable: r[1], dir: r[2]}
		if err := json.Unmarshal([]byte(r[0]), &rec.delivered); err != nil {
			t.Fatalf("the notifier read %q: %v", r[0], err)
		}
		got = append(got, rec)
	}
	return got
}

// toldItsBoard fails unless the payload, the variable and the directory of r are all root.
func toldItsBoard(t *testing.T, r told, root string) {
	t.Helper()
	if r.Board != root || r.variable != root || r.dir != root {
		t.Errorf("board %q, BERIMBAU_PROJECT %q, directory %q; want all %q", r.Board, r.variable, r.dir, root)
	}
}

// TestNotifierIsToldItsBoard: one notifier serving two boards learns which board each
// event came from, and runs in it.
func TestNotifierIsToldItsBoard(t *testing.T) {
	t.Parallel()
	benches := []*bench{flowBench(t), flowBench(t)}
	out := filepath.Join(t.TempDir(), "told")
	n := benches[0].boardRecorder(out)
	var cards []string
	for _, b := range benches {
		b.deps.Config.Notifiers = []config.Notifier{n}
		b.pass(b.deps)
		cards = append(cards, b.untaken().ID)
		if w := b.pass(b.deps); len(w) > 0 {
			t.Fatalf("warnings: %v", w)
		}
	}
	got := records(t, out)
	if len(got) != 2 {
		t.Fatalf("got %d records, want one per board: %+v", len(got), got)
	}
	for i, r := range got {
		toldItsBoard(t, r, boards.Real(benches[i].root))
		if r.Card == nil || r.Card.ID != cards[i] {
			t.Errorf("record %d is about %+v, want card %s", i, r.Card, cards[i])
		}
	}
	if got[0].Board == got[1].Board {
		t.Errorf("both records name the board %q", got[0].Board)
	}
}

// TestNotifierBoardThroughASymlink: a root reached through a link is named by its
// real path.
func TestNotifierBoardThroughASymlink(t *testing.T) {
	t.Parallel()
	b := flowBench(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(b.root, link); err != nil {
		t.Fatal(err)
	}
	b.deps.Root = link
	out := filepath.Join(b.out, "told")
	b.deps.Config.Notifiers = []config.Notifier{b.boardRecorder(out)}
	b.pass(b.deps)
	b.untaken()
	b.pass(b.deps)
	got := records(t, out)
	if len(got) != 1 {
		t.Fatalf("got %d records, want 1: %+v", len(got), got)
	}
	toldItsBoard(t, got[0], boards.Real(b.root))
}

// TestNotifierEnvironment: the notifier sees PATH, HOME, BERIMBAU_NOTIFIER,
// BERIMBAU_PROJECT and the names it lists, and nothing else of berimbau's environment.
func TestNotifierEnvironment(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("no /proc to read a process's initial environment from")
	}
	t.Setenv("DISPLAY", ":9")
	t.Setenv("BERIMBAU_TEST_SECRET", "do not pass")
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	n := b.script("env", fmt.Sprintf(`tr '\0' '\n' < /proc/$$/environ > '%s'`, filepath.Join(b.out, "env")), event.CardCreated)
	n.Self, n.Env = true, []string{"DISPLAY", "UNSET_NAME"}
	b.deps.Config.Notifiers = []config.Notifier{n}
	b.pass(b.deps)
	b.untaken()
	b.pass(b.deps)
	got := strings.Split(strings.TrimSpace(b.read("env")), "\n")
	slices.Sort(got)
	want := []string{"BERIMBAU_NOTIFIER=env", "BERIMBAU_PROJECT=" + boards.Real(b.root), "DISPLAY=:9", "HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
	if !slices.Equal(got, want) {
		t.Fatalf("the notifier's environment is %q, want %q", got, want)
	}
}

// TestNoNotifierLeavesNoCursor: a pass with no notifier removes the cursor, so turning
// one on later starts from a first pass instead of replaying the gap.
func TestNoNotifierLeavesNoCursor(t *testing.T) {
	t.Parallel()
	b := newBench(t, gated, map[string]string{"agents/work": "true", "agents/ship": "true"})
	b.deps.Config.Notifiers = []config.Notifier{b.notifier("desk")}
	b.pass(b.deps)
	dir := filepath.Join(b.root, ".berimbau", "runs", "notify")
	if _, found, _ := notify.Read(dir); !found {
		t.Fatal("a pass with a notifier wrote no cursor")
	}
	b.deps.Config.Notifiers = nil
	b.pass(b.deps)
	if _, found, _ := notify.Read(dir); found {
		t.Fatal("a pass with no notifier kept the cursor")
	}
	b.take(b.untaken().ID)
	n := b.notifier("desk")
	n.Self, n.About = true, "all"
	b.deps.Config.Notifiers = []config.Notifier{n}
	b.pass(b.deps)
	if got := b.got("desk"); len(got) != 0 {
		t.Fatalf("turning the notifier on again replayed %v", kindsOf(got))
	}
}

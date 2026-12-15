package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"berimbau/internal/engine"
	"berimbau/internal/stamp"
	"berimbau/internal/state"
)

// go test ./internal/cli -run Status -args -update-status writes the goldens again.
var updateStatus = flag.Bool("update-status", false, "write internal/cli/testdata/status_*.golden")

var statusNow = time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)

// statusView is card n: its Short is card000n, its Head is n unless a test sets it.
func statusView(n int, status state.Status, age time.Duration, title string) engine.View {
	return engine.View{
		Short: fmt.Sprintf("card%04d", n),
		Card: state.Card{ID: fmt.Sprintf("card%022d", n), Title: title, Step: "build", Status: status,
			Head: fmt.Sprintf("%026d", n), Since: state.Stamp{At: stamp.Of(statusNow.Add(-age))}},
	}
}

func statusBoard(views ...engine.View) engine.Overview {
	return engine.Overview{Cards: views, WIP: 2, Used: 1, Name: "proj", Now: stamp.Of(statusNow)}
}

func rendered(t *testing.T, o engine.Overview, opts statusOpts) string {
	t.Helper()
	var b strings.Builder
	if err := renderStatus(&b, o, opts); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "status_"+name+".golden")
	if *updateStatus {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s:\n%s\nwant\n%s", path, got, want)
	}
}

// onePerState is a card in each of the eight statuses.
func onePerState() engine.Overview {
	gate := statusView(1, state.AwaitingHuman, 3*time.Hour, "review the plan")
	gate.Card.Step, gate.Card.Reason = "review", state.ReasonGate
	running := statusView(2, state.Running, 12*time.Minute, "add the parser")
	running.Card.Step, running.Progress = "plan", json.RawMessage(`{"line":"turn 3 · Bash"}`)
	idle := statusView(3, state.Idle, 5*time.Minute, "rename the flag")
	interrupted := statusView(4, state.Interrupted, 2*time.Hour, "port to darwin")
	stopped := statusView(5, state.Stopped, 25*time.Hour, "try another store")
	failed := statusView(6, state.Failed, 50*time.Hour, "fix the race")
	failed.Card.Reason = engine.ReasonAttemptsExhausted
	done := statusView(7, state.Done, time.Hour, "write the docs")
	cancelled := statusView(8, state.Cancelled, 30*time.Hour, "drop the idea")
	return statusBoard(gate, running, idle, interrupted, stopped, failed, done, cancelled)
}

func TestStatusEmptyBoard(t *testing.T) {
	o := statusBoard()
	o.Used, o.WIP = 0, 1
	got := rendered(t, o, statusOpts{})
	if got != "proj · no cards (wip 0/1)\n" {
		t.Fatalf("%q", got)
	}
	golden(t, "empty", got)
}

func TestStatusFlowBehindLines(t *testing.T) {
	behind := func(n int) *engine.FlowBehind { return &engine.FlowBehind{Upstream: "origin/main", Commits: n} }
	worked := stamp.Of(statusNow.Add(-3 * time.Hour))
	const head = "proj · no cards (wip 1/2)\n"
	for _, tc := range []struct {
		name   string
		behind *engine.FlowBehind
		failed *engine.FetchFailure
		want   string
	}{
		{"neither", nil, nil, ""},
		{"one commit", behind(1), nil, "flow behind origin/main: 1 commit changes .berimbau/; run berimbau update\n"},
		{"three commits", behind(3), nil, "flow behind origin/main: 3 commits change .berimbau/; run berimbau update\n"},
		{"failed after a success", nil, &engine.FetchFailure{Upstream: "origin/main", Worked: worked},
			"fetch of origin/main fails; last one worked 3h ago\n"},
		{"failed with none", nil, &engine.FetchFailure{Upstream: "origin/main"}, "fetch of origin/main fails; none has worked yet\n"},
	} {
		o := statusBoard()
		o.FlowBehind, o.FetchFailed = tc.behind, tc.failed
		if got := rendered(t, o, statusOpts{}); got != head+tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, got, head+tc.want)
		}
	}
}

func TestStatusOneCardPerState(t *testing.T) {
	golden(t, "one_per_state", rendered(t, onePerState(), statusOpts{}))
}

// finishedAndOpen is 80 finished cards and 2 open ones.
func finishedAndOpen() engine.Overview {
	var views []engine.View
	for n := range 80 {
		status := state.Done
		if n >= 60 {
			status = state.Cancelled
		}
		views = append(views, statusView(n, status, 48*time.Hour, "old work"))
	}
	views = append(views, statusView(80, state.Running, time.Minute, "the open one"),
		statusView(81, state.Idle, time.Minute, "the next one"))
	return statusBoard(views...)
}

func TestStatusHidesFinished(t *testing.T) {
	got := rendered(t, finishedAndOpen(), statusOpts{})
	if strings.Contains(got, "old work") || strings.Count(got, "\n") >= 10 {
		t.Fatalf("finished cards are listed:\n%s", got)
	}
	golden(t, "hides_finished", got)
}

func TestStatusClosedListsEveryAge(t *testing.T) {
	got := rendered(t, finishedAndOpen(), statusOpts{closed: true})
	done, cancelled, found := strings.Cut(got, "\ncancelled\n")
	open, done, hasDone := strings.Cut(done, "\ndone\n")
	if !found || !hasDone || strings.Count(done, "old work") != 60 || strings.Count(cancelled, "old work") != 20 ||
		!strings.Contains(open, "the open one") || !strings.Contains(open, "the next one") || strings.Contains(got, "hidden") {
		t.Fatalf("--closed:\n%s", got)
	}
	if both := rendered(t, finishedAndOpen(), statusOpts{closed: true, done: true}); both != got {
		t.Errorf("--closed --done:\n%s\nwant\n%s", both, got)
	}
}

func TestStatusDoneHiddenLineNamesClosed(t *testing.T) {
	got := rendered(t, statusBoard(statusView(1, state.Done, 25*time.Hour, "too old")), statusOpts{done: true})
	if !strings.HasSuffix(got, "\n1 done hidden: berimbau status --closed\n") {
		t.Fatalf("--done:\n%s", got)
	}
}

func TestStatusAllListsFinishedLast(t *testing.T) {
	golden(t, "all", rendered(t, onePerState(), statusOpts{all: true}))
}

func TestStatusDoneLast24h(t *testing.T) {
	o := statusBoard(
		statusView(1, state.Done, 23*time.Hour+59*time.Minute, "just inside"),
		statusView(2, state.Done, 24*time.Hour, "on the edge"),
		statusView(3, state.Done, 24*time.Hour+time.Minute, "too old"),
		statusView(4, state.Cancelled, time.Hour, "recently cancelled"),
	)
	golden(t, "done", rendered(t, o, statusOpts{done: true}))
}

const longTitle = "correção do índice: açúcar, maçã e pão em cada linha que o relatório imprime"

func longCard() engine.Overview {
	v := statusView(1, state.Running, time.Minute, longTitle)
	v.Progress = json.RawMessage(`{"line":"turn 12 · Read · a very long path/to/some/file/in/the/tree.go"}`)
	return statusBoard(v)
}

func TestStatusNarrowTerminal(t *testing.T) {
	got := rendered(t, longCard(), statusOpts{width: 40})
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")[2:]
	for _, line := range lines {
		if utf8.RuneCountInString(line) > 40 || !strings.HasSuffix(line, "…") {
			t.Errorf("not cut to 40: %q", line)
		}
	}
	golden(t, "narrow", got)
	if got := rendered(t, longCard(), statusOpts{width: 5}); !strings.Contains(got, "  correção …\n") {
		t.Errorf("width 5 keeps no 10 runes of title:\n%s", got)
	}
}

func TestStatusNotATerminal(t *testing.T) {
	got := rendered(t, longCard(), statusOpts{})
	if !strings.Contains(got, longTitle) || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("cut or coloured:\n%q", got)
	}
	golden(t, "not_a_terminal", got)
}

func TestStatusColor(t *testing.T) {
	got := rendered(t, onePerState(), statusOpts{color: true})
	golden(t, "color", got)
	var yellowed, redded []string
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, yellow) {
			yellowed = append(yellowed, line)
		}
		if strings.HasPrefix(line, red) {
			redded = append(redded, line)
		}
	}
	if len(yellowed) != 2 || !strings.Contains(yellowed[0], "waits for you") || !strings.Contains(yellowed[1], "card0001") {
		t.Errorf("yellow: %q", yellowed)
	}
	if len(redded) != 1 || !strings.Contains(redded[0], "card0006") {
		t.Errorf("red: %q", redded)
	}
	plain := strings.NewReplacer(yellow, "", red, "", reset, "").Replace(got)
	if want := rendered(t, onePerState(), statusOpts{}); plain != want {
		t.Errorf("colour changes the text:\n%s\nwant\n%s", plain, want)
	}
}

func TestStatusNewestFirst(t *testing.T) {
	var views []engine.View
	n := 0
	for _, status := range []state.Status{state.AwaitingHuman, state.Running, state.Idle, state.Failed} {
		for _, head := range []string{"1", "2"} { // the older Head first, against the order wanted
			n++
			v := statusView(n, status, time.Minute, "head "+head)
			v.Card.Head = head
			views = append(views, v)
		}
	}
	golden(t, "newest_first", rendered(t, statusBoard(views...), statusOpts{}))
}

func TestStatusAge(t *testing.T) {
	for _, c := range []struct {
		age  time.Duration
		want string
	}{
		{-5 * time.Second, "0m"}, {0, "0m"}, {59 * time.Second, "0m"}, {12 * time.Minute, "12m"},
		{59*time.Minute + 59*time.Second, "59m"}, {time.Hour, "1h"}, {23 * time.Hour, "23h"},
		{24 * time.Hour, "1d"}, {72 * time.Hour, "3d"},
	} {
		if got := ageText(stateAge(stamp.Of(statusNow), stamp.Of(statusNow.Add(-c.age)))); got != c.want {
			t.Errorf("age %s = %q, want %q", c.age, got, c.want)
		}
	}
}

func TestStatusRoomAndHolds(t *testing.T) {
	began := stamp.Of(time.Date(2026, 1, 10, 11, 30, 0, 0, time.Local))
	reserver := statusView(1, state.Idle, time.Minute, "reserves")
	reserver.ShortOfRoom, reserver.ReservedSince = true, &began
	short := statusView(2, state.Idle, time.Minute, "short of room")
	short.ShortOfRoom = true
	held := statusView(3, state.Idle, time.Minute, "not taken")
	held.Hold = &engine.Hold{Reason: "needs_take", Detail: "run take"}
	newer := statusView(4, state.Idle, time.Minute, "from a newer one")
	newer.Hold = &engine.Hold{Reason: engine.HoldNewerEngine, Detail: "written by a newer berimbau: upgrade"}
	dirty := &engine.Hold{Reason: engine.HoldFlowDirty, Detail: "`.berimbau/` has uncommitted changes, and this detail is longer than the terminal is wide"}
	a := statusView(5, state.Idle, time.Minute, "dirty one")
	a.Hold = dirty
	b := statusView(6, state.Idle, time.Minute, "dirty two")
	b.Hold = dirty
	unknown := statusView(7, state.AwaitingHuman, time.Minute, "a reason no one knows")
	unknown.Card.Reason = "moon_phase"
	got := rendered(t, statusBoard(reserver, short, held, newer, a, b, unknown), statusOpts{width: 60})
	if strings.Count(got, dirty.Detail) != 1 || !strings.HasSuffix(got, "hold: "+dirty.Reason+": "+dirty.Detail+"\n") {
		t.Errorf("the checkout hold is not once, whole, at the end:\n%s", got)
	}
	golden(t, "room_and_holds", got)
}

func TestStatusReasonsHaveWords(t *testing.T) {
	for _, reason := range []string{engine.ReasonAttemptsExhausted, engine.ReasonResumesExhausted, engine.ReasonNoAgentMatched,
		engine.ReasonGate, engine.ReasonBoardChanged, engine.ReasonWorkspaceFailed, engine.ReasonTooHeavy, engine.ReasonNotYetRepeated,
		state.ReasonLogTampered, state.ReasonGate, state.ReasonAgentNeedsHuman} {
		if reasonWords[reason] == "" {
			t.Errorf("reason %q has no words", reason)
		}
	}
}

func TestStatusCleansText(t *testing.T) {
	v := statusView(1, state.Running, time.Minute, "a \x1btitle\r\twith\x00 controls\nand a body")
	v.Progress = json.RawMessage(`{"line":"one\nline\u001b[31m of\tprogress"}`)
	got := rendered(t, statusBoard(v), statusOpts{})
	if strings.ContainsAny(got, "\x1b\r\t\x00") || strings.Count(got, "\n") != 4 {
		t.Errorf("not cleaned:\n%q", got)
	}
	golden(t, "cleans_text", got)
}

func TestStatusJSONUnchanged(t *testing.T) {
	o := onePerState()
	for i := range o.Cards {
		o.Cards[i].ShortOfRoom = true
	}
	data, err := json.MarshalIndent(jsonOf(o), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "json", string(data)+"\n")
}

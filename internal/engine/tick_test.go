package engine_test

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
	"berimbau/internal/page"
	"berimbau/internal/proc"
	"berimbau/internal/state"
	"berimbau/internal/store/filestore"
	"berimbau/internal/supervise"
	"berimbau/internal/testenv"
)

var (
	self    string
	testEnv = map[string]string{"PATH": "/usr/bin:/bin", "LANG": "C", "GH_TOKEN": "not-for-agents"}
	sys     proc.OS
)

// TestMain makes the test binary its own supervisor, and gives every agent and check
// PATH=/usr/bin:/bin and a HOME of its own.
func TestMain(m *testing.M) {
	if os.Getenv("BERIMBAU_TEST_SUPERVISE") == "1" {
		os.Exit(supervise.Main(os.Args[len(os.Args)-1]))
	}
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	self = exe
	engine.Version = "0.1.0" // a dev build meets any min_engine, and these tests need one that does not
	home, err := os.MkdirTemp("", "berimbau-home-")
	if err != nil {
		panic(err)
	}
	testEnv["HOME"] = home
	os.Setenv("BERIMBAU_TEST_SUPERVISE", "1")
	for k, v := range testEnv {
		os.Setenv(k, v)
	}
	code := m.Run()
	os.RemoveAll(home)
	testenv.RemoveState()
	os.Exit(code)
}

// bench is a project whose agents and checks are shell scripts. Each script starts
// with OUT set to a directory where it can leave what it saw. Its flow is a fake git
// checkout, already active on the board.
type bench struct {
	t     testing.TB
	root  string
	out   string
	files *filestore.Store
	fake  *flowtest.Fake
	deps  engine.Deps
	hook  func(point string)
}

// inOrder mints every id above the one before it, across every checkout of a bench
// (they share it), and above its bound when it has one. Tests rely on ids sorting in
// the order they were minted: cards by creation, and two writes after the same head
// (a take racing a cancel) by which came first. Two real-clock ids minted within one
// millisecond, or after the wall clock stepped back (WSL2 resyncs it), sort at random.
type inOrder struct {
	gen  ids.IDGen
	mu   sync.Mutex
	last string
}

func (g *inOrder) New(after string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last = g.gen.New(max(after, g.last))
	return g.last
}

func TestBenchCardsSortByCreationWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	clock := idstest.NewFakeClock(time.Now())
	g := &inOrder{gen: ids.NewGen(clock, rand.Reader)}
	first := g.New("")
	clock.Advance(-2 * time.Second)
	if second := g.New(""); second <= first {
		t.Fatalf("the second card %s sorts before the first %s", second, first)
	}
}

// Two writes after the same head, minted in the same millisecond, sort in the order
// they were minted (a take racing a cancel in TestUpdateReportsAnIgnoredTakeAndGoesOn).
func TestBenchWritesAfterOneHeadSortByMinting(t *testing.T) {
	t.Parallel()
	clock := idstest.NewFakeClock(time.Now())
	g := &inOrder{gen: ids.NewGen(clock, rand.Reader)}
	head := g.New("")
	for range 200 {
		first := g.New(head)
		if second := g.New(head); second <= first || first <= head {
			t.Fatalf("after %s: the second write %s does not sort after the first %s", head, second, first)
		}
	}
}

// forward is a clock that always moves forward. Tests compare the times of events,
// and the wall clock can step back between two of them.
type forward struct {
	clock ids.Clock
	mu    sync.Mutex
	last  time.Time
}

func (c *forward) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Round(0) drops the monotonic reading, so the wall times are what is compared:
	// they are all an event keeps.
	now := c.clock.Now().Round(0)
	if !now.After(c.last) {
		now = c.last.Add(time.Nanosecond)
	}
	c.last = now
	return now
}

func TestBenchEventTimesGoForwardWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	clock := idstest.NewFakeClock(time.Now())
	c := &forward{clock: clock}
	first := c.Now()
	clock.Advance(-2 * time.Second)
	if second := c.Now(); !second.After(first) {
		t.Fatalf("the second time %s is not after the first %s", second, first)
	}
}

func newBench(t testing.TB, boardTOML string, scripts map[string]string) *bench {
	t.Helper()
	root := t.TempDir()
	b := &bench{t: t, root: root, out: t.TempDir()}
	write(t, filepath.Join(root, ".berimbau", "board.toml"), boardTOML)
	for name, body := range scripts {
		path := filepath.Join(root, ".berimbau", name)
		write(t, path, fmt.Sprintf("#!/bin/sh\nOUT='%s'\n%s\n", b.out, body))
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	brd, err := board.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	b.files = &filestore.Store{Root: filepath.Join(root, ".berimbau", "store"), Author: "github:ana"}
	b.fake = flowtest.NewFake(boardTOML)
	b.deps = engine.Deps{
		Pages: b.files, IDs: &inOrder{gen: ids.New()}, Clock: &forward{clock: ids.System()}, Repo: b.fake,
		Config: &config.Config{Identity: "github:ana", Machine: "laptop", Consent: "card", KillGrace: 2 * time.Second,
			InlineWait: 10 * time.Second, Env: map[string][]string{}},
		Root: root, Board: brd, Actor: ana, Supervisor: []string{self},
	}
	t.Cleanup(func() { b.nothingLeftIn(root) })
	b.activate(b.deps)
	return b
}

// activate is `update --yes` in the checkout d.
func (b *bench) activate(d engine.Deps) engine.UpdateReport {
	b.t.Helper()
	rep, err := engine.Open(d).Update(ctx, yes)
	if err != nil {
		b.t.Fatal(err)
	}
	return rep
}

func yes(engine.UpdateReport) (bool, error) { return true, nil }

// take is `take` in b's checkout.
func (b *bench) take(card string) state.Card {
	b.t.Helper()
	took, err := engine.Open(b.deps).Take(ctx, card)
	if err != nil {
		b.t.Fatal(err)
	}
	return took.Card
}

// checkout is a second checkout of b's project on the same machine: its own root, run
// directories and lock, over b's store. Call it before the first tick.
func (b *bench) checkout() engine.Deps {
	b.t.Helper()
	root := b.t.TempDir()
	if err := os.CopyFS(root, os.DirFS(b.root)); err != nil {
		b.t.Fatal(err)
	}
	brd, err := board.Load(root)
	if err != nil {
		b.t.Fatal(err)
	}
	d := b.deps
	d.Root, d.Board, d.Repo = root, brd, b.fake.Clone()
	b.t.Cleanup(func() { b.nothingLeftIn(root) })
	return d
}

func write(t testing.TB, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (b *bench) engine() *engine.Engine {
	e := engine.Open(b.deps)
	if b.hook != nil {
		engine.SetHook(e, b.hook)
	}
	return e
}

// newCard is `add` in b's checkout. It is setup, so b.hook does not see it.
func (b *bench) newCard(body string) state.Card {
	b.t.Helper()
	c, err := engine.Open(b.deps).New(ctx, "a card", body)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.take(c.ID)
}

// tick runs one tick on a fresh engine and fails on any error.
func (b *bench) tick() engine.TickResult {
	b.t.Helper()
	res, err := b.engine().Tick(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, c := range res.Cards {
		if c.Err != nil {
			b.t.Fatalf("tick failed on card %s: %v (acts %v)", c.Card, c.Err, c.Acts)
		}
	}
	return res
}

func (b *bench) view(card string) engine.View {
	b.t.Helper()
	v, err := b.engine().Card(ctx, card)
	if err != nil {
		b.t.Fatal(err)
	}
	return v
}

// stallWindow is how long a test waits for a card that makes no progress, where progress is
// any change in what stallState sees. A slow machine makes slow progress and never reaches
// it; only a card that stands still this long is stuck.
const stallWindow = 20 * time.Second

// stallState fingerprints a card's progress: its status, step, event count and the files of
// its runs and jobs.
func (b *bench) stallState(card string) string {
	b.t.Helper()
	v := b.view(card)
	files, _ := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", card, "*", "*", "*"))
	more, _ := filepath.Glob(filepath.Join(b.root, ".berimbau", "runs", card, "*", "*", "*", "*"))
	return fmt.Sprintf("%+v events %d files %d", v.Card, len(v.Records), len(files)+len(more))
}

// until ticks until the card meets cond, for as long as it makes progress.
func (b *bench) until(card, what string, cond func(state.Card) bool) state.Card {
	b.t.Helper()
	last, since := "", time.Now()
	for ; ; time.Sleep(20 * time.Millisecond) {
		b.tick()
		if c := b.view(card).Card; cond(c) {
			return c
		}
		if s := b.stallState(card); s != last {
			last, since = s, time.Now()
		} else if time.Since(since) > stallWindow {
			b.t.Fatalf("card never got %s, and made no progress for %v: %s", what, stallWindow, last)
		}
	}
}

func quiet(c state.Card) bool {
	return len(c.Open) == 0 && !slices.Contains([]state.Status{state.Idle, state.Running, state.Interrupted}, c.Status)
}

func is(s state.Status) func(state.Card) bool {
	return func(c state.Card) bool { return c.Status == s && len(c.Open) == 0 }
}

func agentRunning(c state.Card) bool { return c.Status == state.Running && c.Phase == state.Agent }

func kinds(v engine.View) []event.Kind {
	var out []event.Kind
	for _, r := range v.Records {
		out = append(out, r.Kind)
	}
	return out
}

func dataOf[T any](t testing.TB, v engine.View, k event.Kind) []T {
	t.Helper()
	var out []T
	for _, r := range v.Records {
		if r.Kind != k {
			continue
		}
		var d T
		if err := json.Unmarshal(r.Data, &d); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func outcomes(t testing.TB, v engine.View) []string {
	var out []string
	for _, d := range dataOf[event.RunEndedData](t, v, event.RunEnded) {
		out = append(out, d.Outcome)
	}
	return out
}

// read returns what the scripts left in OUT under name, "" when nothing.
func (b *bench) read(name string) string {
	data, err := os.ReadFile(filepath.Join(b.out, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatal(err)
	}
	return string(data)
}

func (b *bench) waitFor(name string) {
	b.t.Helper()
	eventually(b.t, name, func() bool { _, err := os.Stat(filepath.Join(b.out, name)); return err == nil })
}

func eventually(t testing.TB, what string, cond func() bool) bool {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("timed out waiting for %s", what)
			return false
		}
	}
	return true
}

// groupLeft reports whether anything of the group that leader led is still running.
func groupLeft(leader event.ProcID) bool {
	if leader.PID <= 1 || !sys.GroupAlive(leader.PID) {
		return false
	}
	tok, _ := sys.Token(leader.PID)
	return tok == "" || tok == leader.Start
}

func pidAlive(t testing.TB, b *bench, name string) bool {
	pids := strings.Fields(b.read(name))
	if len(pids) == 0 {
		t.Fatalf("%s: no pid", name)
	}
	pid, err := strconv.Atoi(pids[len(pids)-1]) // the last agent started
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	_, alive := sys.Token(pid)
	return alive
}

// nothingLeftIn fails the test when a supervisor or agent group it started in root
// outlives it, and kills what it finds.
func (b *bench) nothingLeftIn(root string) {
	var procs []contract.Proc
	filepath.WalkDir(filepath.Join(root, ".berimbau", "runs"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == contract.ProcFile {
			if p, err := contract.ReadProc(filepath.Dir(path)); err == nil {
				procs = append(procs, p)
			}
		}
		return nil
	})
	for _, p := range procs {
		if !eventually(b.t, fmt.Sprintf("supervisor %d and group %d to be gone", p.Supervisor.PID, p.PGID()), func() bool {
			return !proc.Alive(sys, p.Supervisor) && !groupLeft(p.Agent)
		}) {
			syscall.Kill(p.Supervisor.PID, syscall.SIGKILL)
			proc.KillGroup(sys, p.Agent, syscall.SIGKILL)
		}
	}
}

const twoSteps = `
[[step]]
id = "plan"
agents = [{ name = "ok" }]
next = "build"

[[step]]
id = "build"
agents = [{ name = "ok" }]
`

func TestTrueAdvancesToDone(t *testing.T) {
	t.Parallel()
	b := newBench(t, twoSteps, map[string]string{"agents/ok": `echo "$BERIMBAU_STEP" >> "$OUT/ran"`})
	c := b.newCard("")
	b.until(c.ID, "done", is(state.Done))
	want := []event.Kind{event.CardCreated, event.Taken, event.Claimed, event.RunStarted, event.RunEnded, event.StepEntered,
		event.Claimed, event.RunStarted, event.RunEnded, event.CardDone}
	if got := kinds(b.view(c.ID)); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if got := b.read("ran"); got != "plan\nbuild\n" {
		t.Fatalf("agents ran in %q", got)
	}
}

func TestFailingAgentUsesUpItsAttempts(t *testing.T) {
	t.Parallel()
	for _, onExhausted := range []string{"awaiting_human", "failed"} {
		t.Run(onExhausted, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, fmt.Sprintf("[defaults]\non_exhausted = %q\n\n[[step]]\nid = \"fix\"\nagents = [{ name = \"bad\" }]\n", onExhausted),
				map[string]string{"agents/bad": `echo "$BERIMBAU_ATTEMPT" >> "$OUT/attempts"; exit 1`})
			c := b.until(b.newCard("").ID, onExhausted, is(state.Status(onExhausted)))
			v := b.view(c.ID)
			if c.Reason != engine.ReasonAttemptsExhausted || c.Attempts != 3 || b.read("attempts") != "1\n2\n3\n" {
				t.Fatalf("card %+v after attempts %q", c, b.read("attempts"))
			}
			if got := outcomes(t, v); !slices.Equal(got, []string{"failed", "failed", "failed"}) {
				t.Fatalf("outcomes %v", got)
			}
		})
	}
}

func TestNotYetRunsAgainOnTheSameAttempt(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"slow\" }]\n", map[string]string{"agents/slow": `
n=$(( $(cat "$OUT/n" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/n"
echo "$BERIMBAU_ATTEMPT" >> "$OUT/attempts"
[ $n -ge 3 ] || exit 75`})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if got := b.read("attempts"); got != "1\n1\n1\n" {
		t.Fatalf("BERIMBAU_ATTEMPT per run: %q", got)
	}
	if got := outcomes(t, b.view(c.ID)); !slices.Equal(got, []string{"not_yet", "not_yet", "done"}) {
		t.Fatalf("outcomes %v", got)
	}
}

func TestAgentNeedsHuman(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ask\" }]\n", map[string]string{"agents/ask": "exit 76"})
	c := b.until(b.newCard("").ID, "awaiting_human", is(state.AwaitingHuman))
	if c.Reason != "agent_needs_human" || c.Attempts != 0 {
		t.Fatalf("card %+v", c)
	}
}

func TestTimeoutKillsTheWholeGroupAndUsesAnAttempt(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"hang\" }]\ntimeout = \"300ms\"\nmax_attempts = 1\n",
		map[string]string{"agents/hang": `sleep 30 & echo $! > "$OUT/child"; wait`})
	c := b.until(b.newCard("").ID, "awaiting_human", is(state.AwaitingHuman))
	ended := dataOf[event.RunEndedData](t, b.view(c.ID), event.RunEnded)
	if c.Attempts != 1 || c.Reason != engine.ReasonAttemptsExhausted || len(ended) != 1 || ended[0].Outcome != "timeout" {
		t.Fatalf("card %+v, run_ended %+v", c, ended)
	}
	eventually(t, "the grandchild sleep to be gone", func() bool { return !pidAlive(t, b, "child") })
}

func TestTermIgnoredEscalatesToKill(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"stubborn\" }]\ntimeout = \"300ms\"\nmax_attempts = 1\n",
		map[string]string{"agents/stubborn": `trap '' TERM; sleep 30`})
	b.deps.Config.KillGrace = 300 * time.Millisecond
	c := b.until(b.newCard("").ID, "awaiting_human", is(state.AwaitingHuman))
	ended := dataOf[event.RunEndedData](t, b.view(c.ID), event.RunEnded)
	if len(ended) != 1 || ended[0].Outcome != "timeout" || ended[0].Signal != "kill" || ended[0].ExitCode != 137 {
		t.Fatalf("run_ended %+v", ended)
	}
}

func TestFailedExitCheckFeedsTheNextAttempt(t *testing.T) {
	t.Parallel()
	b := newBench(t, `
[[step]]
id = "fix"
agents = [{ name = "fixer" }]
exit = [{ check = "review" }]
next = "ship"

[[step]]
id = "ship"
`, map[string]string{
		"agents/fixer": `echo "$BERIMBAU_ATTEMPT:$(cat "$BERIMBAU_FEEDBACK" 2>/dev/null)" >> "$OUT/seen"`,
		"checks/review": `
n=$(( $(cat "$OUT/reviews" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/reviews"
[ $n -gt 2 ] || { echo "fix X"; exit 1; }`,
	})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if got := b.read("seen"); got != "1:\n2:fix X\n3:fix X\n" {
		t.Fatalf("the fixer saw attempt:feedback %q", got)
	}
	if v := b.view(c.ID); !slices.Contains(kinds(v), event.StepEntered) || c.Step != "ship" {
		t.Fatalf("card %+v, events %v", c, kinds(v))
	}
}

func TestExitCheckNotYetWritesNoEvent(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"later\" }]\n", map[string]string{
		"agents/ok":    "true",
		"checks/later": `echo x >> "$OUT/runs"; exit 75`,
	})
	c := b.until(b.newCard("").ID, "its exit check", func(c state.Card) bool {
		return c.Phase == state.Exit && b.read("runs") != ""
	})
	before := kinds(b.view(c.ID))
	// A tick waits on a check job still running, so count runs, not ticks.
	deadline := time.Now().Add(10 * time.Second)
	for strings.Count(b.read("runs"), "x") < 6 {
		if time.Now().After(deadline) {
			t.Fatalf("the check ran %d times in 10s; want it rerun on later ticks", strings.Count(b.read("runs"), "x"))
		}
		time.Sleep(10 * time.Millisecond)
		b.tick()
	}
	if after := kinds(b.view(c.ID)); !slices.Equal(after, before) {
		t.Fatalf("events went from %v to %v", before, after)
	}
}

// TestNotYetCheckRunsOncePerTick: the engine's wall clock disagrees with the
// supervisor's, as when the host steps its clock between the two processes' reads.
// Ahead, a 75 written in this tick ends before the tick began; behind, a 75 written
// in the last tick ends after this one began. A check that says 75 still runs once a
// tick.
func TestNotYetCheckRunsOncePerTick(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		off  time.Duration
	}{{"engine clock ahead", 10 * time.Second}, {"engine clock behind", -10 * time.Second}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"later\" }]\n", map[string]string{
				"agents/ok":    "true",
				"checks/later": `echo x >> "$OUT/runs"; exit 75`,
			})
			b.until(b.newCard("").ID, "its exit check", func(c state.Card) bool {
				return c.Phase == state.Exit && b.read("runs") != ""
			})
			b.deps.Clock = idstest.NewFakeClock(time.Now().Add(tc.off))
			for i := range 3 {
				before := strings.Count(b.read("runs"), "x")
				b.tick()
				if n := strings.Count(b.read("runs"), "x") - before; n != 1 {
					t.Fatalf("tick %d ran the check %d times, want once", i+1, n)
				}
			}
		})
	}
}

func TestFailedEnterCheckKeepsTheAgentOut(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"fixer\" }]\nenter = [{ check = \"ready\" }]\n", map[string]string{
		"agents/fixer": `echo ran > "$OUT/ran"`,
		"checks/ready": `echo "no PR yet"; exit 1`,
	})
	c := b.until(b.newCard("").ID, "awaiting_human", is(state.AwaitingHuman))
	if c.Reason != "enter_check_fail" || c.Feedback == nil || c.Feedback.Text != "no PR yet\n" {
		t.Fatalf("card %+v", c)
	}
	if b.read("ran") != "" || len(c.Open) != 0 {
		t.Fatal("the agent ran after its enter check failed")
	}
}

func TestWhenFalseRoutesToTheNextEntry(t *testing.T) {
	t.Parallel()
	b := newBench(t, `
[[step]]
id = "fix"
agents = [{ name = "ui", when = [{ check = "touches-ui" }] }, { name = "fallback" }]
`, map[string]string{
		"agents/ui":         `echo ran > "$OUT/ui"`,
		"agents/fallback":   `echo ran > "$OUT/fallback"`,
		"checks/touches-ui": "exit 1",
	})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	if b.read("ui") != "" || b.read("fallback") == "" {
		t.Fatal("entry 1 should have run instead of entry 0")
	}
	claims := dataOf[event.ClaimedData](t, b.view(c.ID), event.Claimed)
	if len(claims) != 1 || claims[0].Entry != 1 || claims[0].Agent != "fallback" ||
		!reflect.DeepEqual(claims[0].When, []event.CheckRun{{Check: "touches-ui", Outcome: "fail", Code: 1, Ms: claims[0].When[0].Ms}}) {
		t.Fatalf("claims %+v", claims)
	}
}

// TestCheckSpendIsRecorded: a check that leaves usage.json in BERIMBAU_JOB_DIR has its
// rows on its record with role check, whatever role the file claims: a passing enter
// check's on claimed, an exit check's on check_result. A garbage usage.json records
// no spend and changes nothing else.
func TestCheckSpendIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, check string
		want        []event.Usage
	}{
		{"usage.json", `printf '{"models":[{"model":"claude-haiku-5-5","tokens_in":40,"tokens_out":10,"cost":0.0123,"role":"scribe"}]}' > "$BERIMBAU_JOB_DIR/usage.json"`,
			[]event.Usage{{Model: "claude-haiku-5-5", TokensIn: 40, TokensOut: 10, Cost: 0.0123, Role: event.RoleCheck}}},
		{"garbage", `echo '{"models":' > "$BERIMBAU_JOB_DIR/usage.json"`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\nenter = [{ check = \"ready\" }]\nexit = [{ check = \"review\" }]\n",
				map[string]string{"agents/ok": "true", "checks/ready": tc.check, "checks/review": tc.check})
			c := b.until(b.newCard("").ID, "done", is(state.Done))
			claims := dataOf[event.ClaimedData](t, b.view(c.ID), event.Claimed)
			if len(claims) != 1 || len(claims[0].Enter) != 1 || !reflect.DeepEqual(claims[0].Enter[0].Models, tc.want) {
				t.Errorf("claimed %+v, want enter models %+v", claims, tc.want)
			}
			results := dataOf[event.CheckResultData](t, b.view(c.ID), event.CheckResult)
			if len(results) != 1 || results[0].Outcome != "pass" || !reflect.DeepEqual(results[0].Models, tc.want) {
				t.Errorf("check_result %+v, want models %+v", results, tc.want)
			}
		})
	}
}

// jwt is shaped like the resume tokens Claude hands out, which ai-memory's sanitizer
// redacts wherever it sees one.
const jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"

func TestDeadSupervisorIsInterruptedAndResumed(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"long\" }]\nmax_resumes = 1\n", map[string]string{"agents/long": `
n=$(( $(cat "$OUT/n" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/n"
printf '%s|%s\n' "$BERIMBAU_ATTEMPT" "$BERIMBAU_RESUME" >> "$OUT/seen"
printf '{"resume_token":"` + jwt + `","resume":"claude --resume ` + jwt + `"}' > "$BERIMBAU_RUN_DIR/meta.json"
sleep 30 & echo $! > "$OUT/child$n"
echo ready > "$OUT/ready$n"
wait`})
	b.files.Scrub = page.Scrub
	c := b.newCard("")

	b.until(c.ID, "a running agent", agentRunning)
	b.killSupervisor(c.ID, 1)
	got := b.until(c.ID, "a resumed run", func(c state.Card) bool { return agentRunning(c) && c.Resumes == 1 })
	eventually(t, "the first run's sleep to die with its interruption", func() bool { return !pidAlive(t, b, "child1") })
	b.killSupervisor(c.ID, 2)
	got = b.until(c.ID, "awaiting_human", is(state.AwaitingHuman))
	eventually(t, "the resumed run's sleep to die with its interruption", func() bool { return !pidAlive(t, b, "child2") })

	if got.Reason != engine.ReasonResumesExhausted || got.Attempts != 0 {
		t.Fatalf("card %+v", got)
	}
	if seen := b.read("seen"); seen != "1|\n1|"+jwt+"\n" {
		t.Fatalf("attempt|resume per run:\n%s", seen)
	}
	want := []event.Kind{event.CardCreated, event.Taken, event.Claimed, event.RunStarted, event.Interrupted, event.Claimed,
		event.Resumed, event.Interrupted, event.Parked}
	if k := kinds(b.view(c.ID)); !slices.Equal(k, want) {
		t.Fatalf("events %v, want %v", k, want)
	}
}

// killSupervisor kills the supervisor of the card's active run once its agent has
// left ready<n> in OUT.
func (b *bench) killSupervisor(card string, n int) {
	b.t.Helper()
	b.waitFor(fmt.Sprintf("ready%d", n))
	r := b.view(card).Card.Active
	if r == nil || r.Started == nil {
		b.t.Fatalf("no started run to interrupt: %+v", b.view(card).Card)
	}
	if err := syscall.Kill(r.Started.Supervisor.PID, syscall.SIGKILL); err != nil {
		b.t.Fatal(err)
	}
	eventually(b.t, "the supervisor to die", func() bool { return !proc.Alive(sys, r.Started.Supervisor) })
}

// TestResumeTokenSurvivesARunWithoutMeta: a resumed run that dies before writing
// meta.json passes on the token and hint of the run it resumed. A run that resumed
// nothing has none to pass on, whatever the card's last run was.
func TestResumeTokenSurvivesARunWithoutMeta(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"flaky\" }]\nmax_resumes = 3\n", map[string]string{"agents/flaky": `
n=$(( $(cat "$OUT/n" 2>/dev/null || echo 0) + 1 )); echo $n > "$OUT/n"
printf '%s|%s\n' "$BERIMBAU_ATTEMPT" "$BERIMBAU_RESUME" >> "$OUT/seen"
case $n in
1) exit 1 ;;
3) printf '{"resume_token":"tok-1","resume":"agent --resume tok-1"}' > "$BERIMBAU_RUN_DIR/meta.json" ;;
5) exit 0 ;;
esac
sleep 30 &
echo ready > "$OUT/ready$n"
wait`})
	c := b.newCard("")

	for n, resumes := range []int{0, 1, 2} {
		b.until(c.ID, fmt.Sprintf("attempt 2 running after %d resumes", resumes), func(c state.Card) bool {
			return agentRunning(c) && c.Attempts == 1 && c.Resumes == resumes
		})
		b.killSupervisor(c.ID, n+2) // run 1 ends by itself
	}
	b.until(c.ID, "done", is(state.Done))

	if seen, want := b.read("seen"), "1|\n2|\n2|\n2|tok-1\n2|tok-1\n"; seen != want {
		t.Errorf("attempt|resume per run:\n%swant:\n%s", seen, want)
	}
	var got [][2]string // token, hint
	for _, r := range b.view(c.ID).Records {
		if r.Kind != event.Interrupted {
			continue
		}
		var d event.InterruptedData
		if err := json.Unmarshal(r.Data, &d); err != nil {
			t.Fatal(err)
		}
		token, err := event.FromHex(d.ResumeHex)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, [2]string{string(token), r.Text["resume"]})
	}
	left := [2]string{"tok-1", "agent --resume tok-1"}
	if want := [][2]string{{}, left, left}; !slices.Equal(got, want) {
		t.Errorf("token and hint per interrupted record %q, want %q", got, want)
	}
}

// TestAgentReadsTheTitleOfACardWithNoBody: the one-line card of `berimbau add "<words>"`
// is all title, and its agent and its checks must see those words.
func TestAgentReadsTheTitleOfACardWithNoBody(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"dump\" }]\nexit = [{ check = \"look\" }]\n", map[string]string{
		"agents/dump": `cat "$BERIMBAU_CARD" > "$OUT/agent-card"`,
		"checks/look": `cat "$BERIMBAU_CARD" > "$OUT/check-card"`,
	})
	b.until(b.newCard("").ID, "done", is(state.Done))
	for _, name := range []string{"agent-card", "check-card"} {
		if got := b.read(name); got != "a card\n" {
			t.Errorf("%s = %q, want the title", name, got)
		}
	}
}

func TestAgentGetsTheContractEnvironment(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("needs /proc")
	}
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"dump\", params = { lang = \"go\" } }]\n"+
		"exit = [{ check = \"look\" }]\ntimeout = \"90s\"\ncheck_timeout = \"45s\"\n", map[string]string{
		"checks/look": `echo "$BERIMBAU_TIMEOUT" > "$OUT/check-timeout"; echo "$BERIMBAU_CONFIG" > "$OUT/check-config"; echo "$BERIMBAU_JOB_DIR" > "$OUT/check-jobdir"`,
		"agents/dump": `
tr '\0' '\n' < /proc/$$/environ > "$OUT/env"
if read x; then echo data; else echo eof; fi > "$OUT/stdin"
cut -d' ' -f5 /proc/$$/stat > "$OUT/pgid"
cat "$BERIMBAU_CARD" > "$OUT/card"
cat "$BERIMBAU_PARAMS" > "$OUT/params"
cat "$BERIMBAU_APPROVALS" > "$OUT/approvals"`,
	})
	b.deps.Config.Env["agent:dump"] = []string{"LANG"}
	b.deps.Config.Path = "/etc/berimbau/config.toml"
	c := b.until(b.newCard("the card text").ID, "done", is(state.Done))

	env := map[string]string{}
	for _, kv := range strings.Split(strings.TrimSpace(b.read("env")), "\n") {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for k := range env {
			if !yield(k) {
				return
			}
		}
	})
	want := []string{"BERIMBAU_APPROVALS", "BERIMBAU_ATTEMPT", "BERIMBAU_CARD", "BERIMBAU_CARD_ID", "BERIMBAU_CONFIG", "BERIMBAU_CONTRACT",
		"BERIMBAU_PARAMS", "BERIMBAU_PROJECT", "BERIMBAU_RUN_DIR", "BERIMBAU_RUN_ID", "BERIMBAU_STEER", "BERIMBAU_STEP", "BERIMBAU_TIMEOUT",
		"HOME", "LANG", "PATH"}
	if !slices.Equal(names, want) {
		t.Fatalf("agent env names %v, want %v", names, want)
	}
	started := dataOf[event.RunStartedData](t, b.view(c.ID), event.RunStarted)[0]
	run := b.view(c.ID).Card.LastRun.ID
	for k, v := range map[string]string{"PATH": "/usr/bin:/bin", "HOME": testEnv["HOME"], "LANG": "C", "BERIMBAU_CONTRACT": "1",
		"BERIMBAU_PROJECT": b.root, "BERIMBAU_CARD_ID": c.ID, "BERIMBAU_STEP": "fix", "BERIMBAU_RUN_ID": run, "BERIMBAU_ATTEMPT": "1",
		"BERIMBAU_TIMEOUT": "90", "BERIMBAU_CONFIG": "/etc/berimbau/config.toml"} {
		if env[k] != v {
			t.Errorf("%s=%q, want %q", k, env[k], v)
		}
	}
	if b.read("card") != "a card\n\nthe card text" || strings.TrimSpace(b.read("params")) != `lang = "go"` || strings.TrimSpace(b.read("approvals")) != "[]" {
		t.Errorf("card %q, params %q, approvals %q", b.read("card"), b.read("params"), b.read("approvals"))
	}
	if got := b.read("check-timeout"); got != "45\n" {
		t.Errorf("exit check BERIMBAU_TIMEOUT=%q, want the step's check_timeout 45", got)
	}
	if got := b.read("check-config"); got != "/etc/berimbau/config.toml\n" {
		t.Errorf("exit check BERIMBAU_CONFIG=%q, want the engine's config path", got)
	}
	if got, jobs := strings.TrimSpace(b.read("check-jobdir")), filepath.Join(b.root, ".berimbau", "runs", c.ID, "jobs")+"/"; !strings.HasPrefix(got, jobs) || !strings.HasSuffix(got, "/exit-0-0") {
		t.Errorf("exit check BERIMBAU_JOB_DIR=%q, want its job directory under %s", got, jobs)
	}
	if b.read("stdin") != "eof\n" {
		t.Errorf("stdin read %q, want eof", b.read("stdin"))
	}
	if pgid, _ := strconv.Atoi(strings.TrimSpace(b.read("pgid"))); pgid != started.PGID || pgid == started.Supervisor.PID {
		t.Errorf("agent pgid %d, run_started pgid %d, supervisor %d", pgid, started.PGID, started.Supervisor.PID)
	}
}

func TestRunOutlivesTheEngineThatLaunchedIt(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"wait\" }]\n",
		map[string]string{"agents/wait": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`})
	c := b.newCard("")
	if _, err := b.engine().Tick(ctx); err != nil {
		t.Fatal(err)
	}
	r := b.view(c.ID).Card.Active
	if r == nil || r.Started == nil || !proc.Alive(sys, r.Started.Supervisor) {
		t.Fatalf("after the first tick: %+v", b.view(c.ID).Card)
	}
	write(t, filepath.Join(b.out, "go"), "")
	b.until(c.ID, "done", is(state.Done))
	if got := outcomes(t, b.view(c.ID)); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("outcomes %v", got)
	}
}

func TestStopCancelOrMoveEndsALiveRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd     string
		do      func(e *engine.Engine, card string) (state.Card, error)
		status  state.Status
		outcome string
	}{
		{"stop", func(e *engine.Engine, card string) (state.Card, error) { return e.Stop(ctx, card, "") }, state.Stopped, "stopped"},
		{"cancel", func(e *engine.Engine, card string) (state.Card, error) { return e.Cancel(ctx, card, "") }, state.Cancelled, "cancelled"},
		{"move", func(e *engine.Engine, card string) (state.Card, error) { return e.Move(ctx, card, "hold", "") }, state.AwaitingHuman, "superseded"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n\n[[step]]\nid = \"hold\"\ngate = \"human\"\n",
				map[string]string{"agents/sleeper": `sleep 30 & echo $! > "$OUT/child"; wait`})
			c := b.newCard("")
			r := b.until(c.ID, "a running agent", agentRunning).Active
			b.waitFor("child")
			if _, err := tc.do(b.engine(), c.ID); err != nil {
				t.Fatal(err)
			}
			if proc.Alive(sys, r.Started.Supervisor) {
				t.Fatalf("the supervisor is alive after %s returned", tc.cmd)
			}
			eventually(t, "the agent group to be gone", func() bool { return !sys.GroupAlive(r.Started.PGID) && !pidAlive(t, b, "child") })
			got := b.until(c.ID, string(tc.status), is(tc.status))
			if o := outcomes(t, b.view(c.ID)); got.Attempts != 0 || !slices.Equal(o, []string{tc.outcome}) {
				t.Fatalf("card %+v, outcomes %v", got, o)
			}
		})
	}
}

func TestTickSkipsWhileTheLockIsHeld(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nagents = [{ name = \"ok\" }]\n", map[string]string{"agents/ok": `echo ran > "$OUT/ran"`})
	c := b.newCard("")
	release := holdLock(t, filepath.Join(b.root, ".berimbau", "runs", ".lock"))
	res, err := b.engine().Tick(ctx)
	if err != nil || !res.Busy || len(res.Cards) != 0 {
		t.Fatalf("tick under a held lock = %+v, %v", res, err)
	}
	if k := kinds(b.view(c.ID)); len(k) != 2 {
		t.Fatalf("a busy tick wrote %v", k)
	}
	release()
	b.until(c.ID, "done", is(state.Done))
}

func TestBrokenCardDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"fix\"\nenter = [{ check = \"ready\" }]\n", map[string]string{"checks/ready": "true"})
	broken := b.newCard("")
	healthy := b.newCard("")
	if err := os.WriteFile(filepath.Join(b.root, ".berimbau", "runs", broken.ID), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := b.engine().Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]bool{}
	for _, c := range res.Cards {
		failed[c.Card] = c.Err != nil
	}
	if !failed[broken.ID] || failed[healthy.ID] {
		t.Fatalf("tick result %+v", res)
	}
	if got := b.view(healthy.ID).Card; got.Status != state.Done {
		t.Fatalf("the healthy card is %s", got.Status)
	}
}

// TestStopCancelOrMoveEndsARunningCheck is a person stopping, cancelling or moving a
// card while its exit check runs. Here the command stops the check; a command made on
// another machine cannot, so the next tick here does. Either way the check is dead
// within seconds, its job directory is gone and its result is never recorded.
func TestStopCancelOrMoveEndsARunningCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cmd    string
		do     func(e *engine.Engine, card string) (state.Card, error)
		status state.Status
	}{
		{"stop", func(e *engine.Engine, card string) (state.Card, error) { return e.Stop(ctx, card, "") }, state.Stopped},
		{"cancel", func(e *engine.Engine, card string) (state.Card, error) { return e.Cancel(ctx, card, "") }, state.Cancelled},
		{"move", func(e *engine.Engine, card string) (state.Card, error) { return e.Move(ctx, card, "hold", "") }, state.AwaitingHuman},
	} {
		for _, where := range []string{"here", "elsewhere"} {
			t.Run(tc.cmd+"/"+where, func(t *testing.T) {
				t.Parallel()
				b := newBench(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\nexit = [{ check = \"slow\" }]\n\n[[step]]\nid = \"hold\"\ngate = \"human\"\n",
					map[string]string{"agents/ok": "true", "checks/slow": `sleep 30 & echo $! > "$OUT/sleep"; wait`})
				b.deps.Config.InlineWait = 0
				c := b.newCard("")
				judging := b.until(c.ID, "its exit check running", func(c state.Card) bool { return c.Phase == state.Exit && b.read("sleep") != "" })
				dir := filepath.Join(b.root, ".berimbau", "runs", c.ID, "jobs", judging.LastRun.ID, "exit-0-0")
				check, err := contract.ReadProc(dir)
				if err != nil {
					t.Fatal(err)
				}
				gone := func() bool {
					return !proc.Alive(sys, check.Supervisor) && !groupLeft(check.Agent) && !pidAlive(t, b, "sleep")
				}

				e := b.engine()
				if where == "elsewhere" {
					desktop := b.deps
					desktop.Root, desktop.Actor.Machine = t.TempDir(), "desktop"
					e = engine.Open(desktop)
				}
				began := time.Now()
				if _, err := tc.do(e, c.ID); err != nil {
					t.Fatal(err)
				}
				if where == "elsewhere" {
					if gone() {
						t.Fatal("a command on another machine stopped this machine's check")
					}
					b.tick()
				}
				if !eventually(t, "the check's supervisor, group and sleep to be gone", gone) {
					return
				}
				// The check sleeps 30 s, so one that ran out on its own takes longer than this. A
				// tighter bound measures how loaded the machine is under the whole suite.
				if took := time.Since(began); took > 20*time.Second {
					t.Errorf("the check was stopped %s after the %s", took, tc.cmd)
				}

				b.tick()
				if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the job directory is still there after a tick: %v", err)
				}
				got := b.until(c.ID, string(tc.status), is(tc.status))
				if k := kinds(b.view(c.ID)); slices.Contains(k, event.CheckResult) {
					t.Fatalf("a check_result was recorded for the stopped check: %v", k)
				}
				if tc.cmd == "move" && (got.Step != "hold" || got.Reason != engine.ReasonGate) {
					t.Fatalf("after the move: %+v", got)
				}
			})
		}
	}
}

func TestChecksOnlyStepLeavesNoJobDirectories(t *testing.T) {
	t.Parallel()
	b := newBench(t, "[[step]]\nid = \"lint\"\nenter = [{ check = \"ready\" }]\nexit = [{ check = \"ready\" }]\nnext = \"ship\"\n\n[[step]]\nid = \"ship\"\nenter = [{ check = \"ready\" }]\n",
		map[string]string{"checks/ready": "true"})
	c := b.until(b.newCard("").ID, "done", is(state.Done))
	jobs, err := os.ReadDir(filepath.Join(b.root, ".berimbau", "runs", c.ID, "jobs"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if len(jobs) != 0 {
		t.Fatalf("job directories left after done: %v", jobs)
	}
}

// checkChain is a board of n steps, each entered through the check "ready".
func checkChain(n int) string {
	var s strings.Builder
	for i := range n {
		fmt.Fprintf(&s, "[[step]]\nid = \"s%d\"\nenter = [{ check = \"ready\" }]\n", i)
		if i < n-1 {
			fmt.Fprintf(&s, "next = \"s%d\"\n", i+1)
		}
	}
	return s.String()
}

// TestTickMarksACutShortTurn: a turn that stops at MaxActs says so in CutShort and
// warns of nothing, and the later ticks end the card.
func TestTickMarksACutShortTurn(t *testing.T) {
	t.Parallel()
	b := newBench(t, checkChain(7), map[string]string{"checks/ready": "true"})
	id := b.newCard("").ID
	first := b.tick()
	if len(first.Cards) != 1 || !first.Cards[0].CutShort || len(first.Cards[0].Warnings) != 0 {
		t.Fatalf("first tick = %+v, want one card cut short with no warning", first.Cards)
	}
	// A step is 3 or 4 acts (whether a check is still running when asked is timing), so
	// MaxActs ends the turn part of the way down the chain.
	if got := b.view(id).Card; got.Status == state.Done || got.Step == "s0" {
		t.Errorf("after the first tick the card is %s at %s, want part of the way", got.Status, got.Step)
	}
	for range 10 {
		if b.view(id).Card.Status == state.Done {
			break
		}
		b.tick()
	}
	if got := b.view(id).Card.Status; got != state.Done {
		t.Fatalf("status = %s, want done", got)
	}
	for _, c := range b.tick().Cards {
		if c.CutShort {
			t.Errorf("a tick on the done card = %+v, want it not cut short", c)
		}
	}

	short := newBench(t, checkChain(2), map[string]string{"checks/ready": "true"})
	short.newCard("")
	if res := short.tick(); len(res.Cards) != 1 || res.Cards[0].CutShort {
		t.Errorf("a short chain's tick = %+v, want it not cut short", res.Cards)
	}
}

// TestEpochOpeningEventsCarryTheStepOwner: new, tick's advance, reject and move each
// record the board's owner and role of the step they enter.
func TestEpochOpeningEventsCarryTheStepOwner(t *testing.T) {
	t.Parallel()
	b := newBench(t, `
[[step]]
id = "plan"
owner = "github:carol"
role = "plan"
agents = [{ name = "ok" }]
next = "build"

[[step]]
id = "build"
owner = "github:bob"
gate = "human"

[[step]]
id = "ship"
role = "validation"
`, map[string]string{"agents/ok": "exit 0"})
	c := b.newCard("")
	created := dataOf[event.CardCreatedData](t, b.view(c.ID), event.CardCreated)
	if c.StepOwner != "github:carol" || created[0].Role != "plan" {
		t.Fatalf("after new: StepOwner %q, card_created %+v", c.StepOwner, created)
	}
	at := b.until(c.ID, "the build gate", func(c state.Card) bool { return c.Reason == engine.ReasonGate })
	entered := dataOf[event.StepEnteredData](t, b.view(c.ID), event.StepEntered)
	if len(entered) != 1 || entered[0].StepOwner != "github:bob" || entered[0].Role != "" || at.Step != "build" || at.StepOwner != "github:bob" {
		t.Fatalf("after advance: step_entered %+v, card at %s owned by %q", entered, at.Step, at.StepOwner)
	}
	bob := engine.Open(b.as("github:bob", b.deps)) // the build gate is bob's to decide
	if _, err := bob.Back(ctx, c.ID, "redo the plan", "plan"); err != nil {
		t.Fatal(err)
	}
	rejected := dataOf[event.RejectedData](t, b.view(c.ID), event.Rejected)
	if len(rejected) != 1 || rejected[0].StepOwner != "github:carol" || rejected[0].Role != "plan" {
		t.Fatalf("after reject: %+v", rejected)
	}
	carol := engine.Open(b.as("github:carol", b.deps))
	for i, m := range []struct{ to, owner, role string }{{"build", "github:bob", ""}, {"ship", "", "validation"}} {
		moved, err := carol.Move(ctx, c.ID, m.to, "")
		if err != nil {
			t.Fatal(err)
		}
		data := dataOf[event.MovedData](t, b.view(c.ID), event.Moved)
		if moved.Step != m.to || moved.StepOwner != m.owner || len(data) != i+1 || data[i].Role != m.role {
			t.Errorf("after move to %s: step %s, StepOwner %q, moved %+v, want %q %q", m.to, moved.Step, moved.StepOwner, data, m.owner, m.role)
		}
	}
}

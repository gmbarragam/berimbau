package runner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	boards "berimbau/internal/board"
	"berimbau/internal/config"
	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/flow/flowtest"
	"berimbau/internal/ids"
	"berimbau/internal/proc"
	"berimbau/internal/store"
	"berimbau/internal/store/filestore"
	"berimbau/internal/supervise"
)

const superviseEnv = "BERIMBAU_TEST_SUPERVISE"

// TestMain lets the test binary be its own supervisor, for the tests that drive the
// engine in this process.
func TestMain(m *testing.M) {
	if os.Getenv(superviseEnv) == "1" {
		os.Exit(supervise.Main(os.Args[len(os.Args)-1]))
	}
	os.Exit(m.Run())
}

const (
	raceBoard    = "runner = \"claude\"\n\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }]\ngate = \"human\"\n"
	raceAgent    = "---\nharness: claude\nmodel: haiku\ntools: Read\nmax_budget_usd: 0.1\n---\nfake-scenario: done\nwork\n"
	staleClaim   = "the claim was stale, so nothing was launched"
	raceRounds   = 50
	raceAtOnce   = 8
	raceDeadline = 60 * time.Second
)

// claimGate holds the Create of a claim page until release is closed, and says on
// arrived that a tick got there.
type claimGate struct {
	store.Pages
	arrived chan struct{}
	release chan struct{}
	open    func() // closes release, once
}

func newClaimGate(pages store.Pages) *claimGate {
	g := &claimGate{Pages: pages, arrived: make(chan struct{}, 1), release: make(chan struct{})}
	g.open = sync.OnceFunc(func() { close(g.release) })
	return g
}

func (g *claimGate) Create(ctx context.Context, p store.NewPage) error {
	if strings.Contains(p.Path, "/claims/") {
		g.arrived <- struct{}{}
		<-g.release
	}
	return g.Pages.Create(ctx, p)
}

type ticked struct {
	res engine.TickResult
	err error
}

// TestTwoCheckoutsRaceToLaunch: two ticks that decided to launch the same slot start
// one agent. Two checkouts cannot both hold consent, because the last take wins. What
// is raced is a stale decision: A has consent, ticks and decides to launch; before A's
// claim lands, B takes the card (nothing is Active yet), ticks and decides the same.
// Both then Create the same claim page.
func TestTwoCheckoutsRaceToLaunch(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skipf("kit tests need python3: %v", err)
	}
	kit, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(kit, "testdata", "bin")
	runner, err := os.ReadFile(filepath.Join(kit, "runner"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(superviseEnv, "1")
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GORACE", "atexit_sleep_ms=0") // or each supervisor of a -race binary takes 1 s to exit
	if got, err := exec.LookPath("claude"); err != nil || got != filepath.Join(fakeBin, "claude") {
		t.Fatalf("claude on PATH is %q (%v), not the fake", got, err)
	}

	for _, variant := range []string{"together", "ordered"} {
		t.Run(variant, func(t *testing.T) {
			var mu sync.Mutex // guards the counts below
			var wins [2]int
			launches, stale := 0, 0
			// The rounds share nothing, and each mostly waits on its processes.
			var wg sync.WaitGroup
			slots := make(chan struct{}, raceAtOnce)
			for round := range raceRounds {
				slots <- struct{}{}
				if t.Failed() {
					break
				}
				wg.Go(func() {
					defer func() { <-slots }()
					t.Run(strconv.Itoa(round), func(t *testing.T) {
						// In ordered, the released checkout's tick returns before the other is
						// released; A and B take turns at going first.
						first := -1
						if variant == "ordered" {
							first = round % 2
						}
						winner, starts, stales := raceRound(t, self, string(runner), first)
						mu.Lock()
						defer mu.Unlock()
						wins[winner]++
						launches += starts
						stale += stales
					})
				})
			}
			wg.Wait()
			t.Logf("rounds %d, winners A %d B %d, launches %d, stale claims %d", raceRounds, wins[0], wins[1], launches, stale)
		})
	}
}

// raceRound races two checkouts, A (0) and B (1), over a fresh file store. first is
// the checkout released alone before the other, or -1 to release both at once. It
// returns the checkout whose claim won, the agents started and the stale claims.
func raceRound(t *testing.T, self, runner string, first int) (winner, starts, stales int) {
	t.Helper()
	ctx := context.Background()
	roots := [2]string{t.TempDir(), t.TempDir()}
	mustWrite(t, filepath.Join(roots[0], ".berimbau", "board.toml"), raceBoard)
	mustWrite(t, filepath.Join(roots[0], ".berimbau", "agents", "a.md"), raceAgent)
	mustWrite(t, filepath.Join(roots[0], ".berimbau", "runners", "claude"), runner)
	if err := os.Chmod(filepath.Join(roots[0], ".berimbau", "runners", "claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(roots[1], os.DirFS(roots[0])); err != nil {
		t.Fatal(err)
	}

	files := &filestore.Store{Root: t.TempDir(), Author: "github:ana"}
	repo := flowtest.NewFake(raceBoard)
	gen := ids.New()
	var gates [2]*claimGate
	var deps [2]engine.Deps
	for i, root := range roots {
		brd, err := boards.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		gates[i] = newClaimGate(files)
		deps[i] = engine.Deps{
			Pages: gates[i], IDs: gen, Clock: ids.System(), Repo: repo,
			Config: &config.Config{Identity: "github:ana", Machine: "laptop", Consent: "card",
				KillGrace: 2 * time.Second, Env: map[string][]string{}},
			Root: root, Board: brd, Supervisor: []string{self},
			Actor: event.Actor{Kind: event.ActorHuman, ID: "github:ana", Machine: "laptop"},
		}
	}
	deps[1].Repo = repo.Clone()

	var wg sync.WaitGroup
	t.Cleanup(func() { // after a failure: let the ticks go, then end what they started
		gates[0].open()
		gates[1].open()
		wg.Wait()
		killSupervisors(roots[:])
	})

	if _, err := engine.Open(deps[0]).Update(ctx, func(engine.UpdateReport) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	card, err := engine.Open(deps[0]).New(ctx, "a card", "do it")
	if err != nil {
		t.Fatal(err)
	}

	var done [2]chan ticked
	for i := range deps {
		if _, err := engine.Open(deps[i]).Take(ctx, card.ID); err != nil {
			t.Fatalf("take in checkout %d: %v", i, err)
		}
		done[i] = make(chan ticked, 1)
		wg.Go(func() {
			res, err := engine.Open(deps[i]).Tick(ctx)
			done[i] <- ticked{res, err}
		})
		select {
		case <-gates[i].arrived:
		case r := <-done[i]:
			t.Fatalf("tick in checkout %d returned without claiming: %+v, %v", i, r.res, r.err)
		case <-time.After(raceDeadline):
			t.Fatalf("tick in checkout %d never claimed", i)
		}
	}

	var results [2]ticked
	wait := func(i int) {
		select {
		case results[i] = <-done[i]:
		case <-time.After(raceDeadline):
			t.Fatalf("tick in checkout %d did not return", i)
		}
	}
	if first < 0 {
		gates[0].open()
		gates[1].open()
		wait(0)
		wait(1)
	} else {
		gates[first].open()
		wait(first)
		gates[1-first].open()
		wait(1 - first)
	}

	waitRunsEnded(t, roots[:])
	var started [2]int
	for i, root := range roots {
		started[i] = agentStarts(t, root)
		starts += started[i]
	}

	var lost [2]bool
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("tick in checkout %d: %v", i, r.err)
		}
		for _, c := range r.res.Cards {
			if c.Err != nil {
				t.Fatalf("tick in checkout %d, card %s: %v (acts %q)", i, c.Card, c.Err, c.Acts)
			}
			if slices.Contains(c.Acts, staleClaim) {
				lost[i] = true
				stales++
			}
		}
	}

	v, err := engine.Open(deps[0]).Card(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	var takers, claimers, claimedRuns, startedRuns []string
	for _, r := range v.Records {
		switch r.Kind {
		case event.Taken:
			takers = append(takers, r.Actor.Checkout)
		case event.Claimed:
			claimers, claimedRuns = append(claimers, r.Actor.Checkout), append(claimedRuns, *r.Run)
		case event.RunStarted:
			startedRuns = append(startedRuns, *r.Run)
		}
	}
	if len(takers) != 2 || takers[0] == takers[1] || len(claimers) != 1 {
		t.Fatalf("taken by %v, claimed by %v: want two checkouts taking and one claim", takers, claimers)
	}
	winner = slices.Index(takers, claimers[0])
	if winner < 0 {
		t.Fatalf("claimed by %s, which never took the card (%v)", claimers[0], takers)
	}
	if !slices.Equal(startedRuns, claimedRuns) {
		t.Errorf("run_started of %v, want the claimed run %v", startedRuns, claimedRuns)
	}
	if starts != 1 || started[winner] != 1 {
		t.Errorf("agent starts: A %d, B %d; want one, in the winner's checkout %d", started[0], started[1], winner)
	}
	if lost[winner] || !lost[1-winner] {
		t.Errorf("stale claim reported by A %v, B %v; want only the loser of checkout %d's win", lost[0], lost[1], winner)
	}
	if first >= 0 && winner != first {
		t.Errorf("checkout %d won, but %d was released first", winner, first)
	}
	return winner, starts, stales
}

// runDirsOf lists the agent run directories a supervisor was asked to run in.
func runDirsOf(root string) []string {
	specs, _ := filepath.Glob(filepath.Join(root, ".berimbau", "runs", "*", "*", "spec.json"))
	for i, s := range specs {
		specs[i] = filepath.Dir(s)
	}
	return specs
}

// waitRunsEnded waits until every run has its exit.json, and neither its supervisor
// nor its agent's process group is left.
func waitRunsEnded(t *testing.T, roots []string) {
	t.Helper()
	end := time.Now().Add(raceDeadline)
	for _, root := range roots {
		for _, dir := range runDirsOf(root) {
			for ; ; time.Sleep(5 * time.Millisecond) {
				_, exitErr := contract.ReadExit(dir)
				p, procErr := contract.ReadProc(dir)
				if exitErr == nil && procErr == nil && !proc.Alive(proc.OS{}, p.Supervisor) &&
					errors.Is(syscall.Kill(-p.PGID(), 0), syscall.ESRCH) {
					break
				}
				if time.Now().After(end) {
					t.Fatalf("run %s did not end: exit.json %v, proc.json %v", dir, exitErr, procErr)
				}
			}
		}
	}
}

// agentStarts counts the agent processes the fake claude logged in root's run
// directories, leaving out the scribe (--safe-mode) and the hook lines.
func agentStarts(t *testing.T, root string) int {
	t.Helper()
	logs, _ := filepath.Glob(filepath.Join(root, ".berimbau", "runs", "*", "*", "fake-claude.log"))
	n := 0
	for _, log := range logs {
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(raw) {
			var call struct {
				Argv []string `json:"argv"`
			}
			if err := json.Unmarshal(line, &call); err != nil {
				t.Fatalf("%s: %v: %s", log, err, line)
			}
			if len(call.Argv) > 0 && !slices.Contains(call.Argv, "--safe-mode") {
				n++
			}
		}
	}
	return n
}

// killSupervisors ends, by pid, any supervisor a failed round left running.
func killSupervisors(roots []string) {
	for _, root := range roots {
		for _, dir := range runDirsOf(root) {
			if p, err := contract.ReadProc(dir); err == nil && p.Supervisor.PID > 1 && proc.Alive(proc.OS{}, p.Supervisor) {
				syscall.Kill(p.Supervisor.PID, syscall.SIGTERM)
			}
		}
	}
}

package cli_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/flow"
	"berimbau/internal/flow/gitrepo"
	"berimbau/internal/machine"
)

// newID is `add --no-take` with args, and the id of the card it made.
func newID(t *testing.T, r *repo, args ...string) string {
	t.Helper()
	var c struct{ ID string }
	if err := json.Unmarshal([]byte(r.ok(append(append([]string{"add", "--no-take"}, args...), "--json")...)), &c); err != nil {
		t.Fatal(err)
	}
	return c.ID
}

func activeBoard(t *testing.T) *repo {
	t.Helper()
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "board")
	r.ok("update", "--yes")
	return r
}

func TestWakeTouchedByEveryWrite(t *testing.T) {
	r := activeBoard(t)
	var id string
	for _, c := range []struct {
		name string
		args func() []string
	}{
		{"add --no-take", func() []string { id = newID(t, r, "one"); return nil }},
		{"add", func() []string { return []string{"add", "two"} }},
		{"take", func() []string { return []string{"take", id} }},
		// Writes no event: the wake is the one for freeing the project lock.
		{"take again", func() []string { return []string{"take", id} }},
		{"assign", func() []string { return []string{"assign", id, "github:bob"} }},
		{"stop", func() []string { return []string{"stop", id} }},
		{"cancel", func() []string { return []string{"cancel", id} }},
	} {
		before := machine.WakeStamp()
		time.Sleep(30 * time.Millisecond)
		if args := c.args(); args != nil {
			r.ok(args...)
		}
		// != as serve and the watch compare it: the wake's mtime is wall clock, which can
		// step back (seen 2026-12-09: 2 s back on WSL), so it is never ordered.
		if after := machine.WakeStamp(); after == before {
			t.Errorf("%s left the wake at %d", c.name, after)
		}
	}
	before := machine.WakeStamp()
	time.Sleep(30 * time.Millisecond)
	for _, args := range [][]string{{"status"}, {"status", "--all"}, {"card", id}, {"inbox"}} {
		r.ok(args...)
	}
	if after := machine.WakeStamp(); after != before {
		t.Errorf("a read-only command touched the wake: %d to %d", before, after)
	}
}

func TestServeWakesOnWake(t *testing.T) {
	var passes atomic.Int32
	times := make(chan time.Time, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := machine.WakeStamp()
	go func() {
		time.Sleep(100 * time.Millisecond)
		machine.Wake()
	}()
	var errb strings.Builder
	start := time.Now()
	cli.ServeLoop(ctx, 5*time.Second, false,
		func() (*boards.Registry, error) { return &boards.Registry{Boards: []boards.Board{{Path: "/a"}}}, nil },
		func(boards.Board) error {
			times <- time.Now()
			if passes.Add(1) == 2 {
				cancel()
			}
			return nil
		},
		func(ctx context.Context, d time.Duration) { machine.Sleep(ctx, d, seen) }, &errb)
	<-times
	second := <-times
	if d := second.Sub(start); d > time.Second {
		t.Fatalf("the second pass began %s after the first, with an interval of 5s", d)
	}
}

func TestStatusAllMachineLine(t *testing.T) {
	rs := two(t)
	if out := rs[0].ok("status", "--all"); !strings.HasSuffix(out, "machine (wip 0/1)\n") {
		t.Fatalf("text does not end with the machine line:\n%s", out)
	}
	var v struct {
		Machine *struct{ Used, WIP int }
		Boards  []any
	}
	if err := json.Unmarshal([]byte(rs[0].ok("status", "--all", "--json")), &v); err != nil || v.Machine == nil ||
		v.Machine.Used != 0 || v.Machine.WIP != 1 || len(v.Boards) != 2 {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestStatusAllMachineLineWithNoBoards(t *testing.T) {
	r := newRepo(t)
	if out := r.ok("status", "--all"); !strings.Contains(out, "no boards registered") || !strings.HasSuffix(out, "machine (wip 0/1)\n") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestStatusWithoutAllHasNoMachineLine(t *testing.T) {
	r := activeBoard(t)
	if out := r.ok("status"); strings.Contains(out, "machine (") {
		t.Fatalf("status shows the machine:\n%s", out)
	}
	if out := r.ok("status", "--json"); strings.Contains(out, `"machine"`) {
		t.Fatalf("status --json has the machine:\n%s", out)
	}
}

func TestMaxWIPOneNeedsNoWorkspaceHook(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	write(t, filepath.Join(p.root, "config.toml"), "identity = \"github:ana\"\nmachine = \"laptop\"\nwip = 3\n", 0o644)
	if _, errOut, code := p.run("tick"); code != 1 || !strings.Contains(errOut, "needs a workspace hook") {
		t.Fatalf("without max_wip: exit %d\n%s", code, errOut)
	}
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	reg := &boards.Registry{Path: file, Boards: []boards.Board{{Path: p.root, MaxWIP: 1}}}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := p.run("tick"); code != 0 {
		t.Fatalf("with max_wip = 1: exit %d\n%s", code, errOut)
	}
}

func TestMaxWIPNeverRaisesTheBoardConfigWIP(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	xdg := t.TempDir()
	t.Setenv("BERIMBAU_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", xdg)

	write(t, filepath.Join(xdg, "berimbau", "config.toml"),
		"identity = \"github:ana\"\nmachine = \"laptop\"\nwip = 3\n", 0o644)
	boardCfg := filepath.Join(t.TempDir(), "board-config.toml")
	write(t, boardCfg, "identity = \"github:ana\"\nmachine = \"laptop\"\nwip = 1\n", 0o644)
	register(t, boards.Board{Path: boards.Real(p.root), Config: boardCfg, MaxWIP: 2})

	out, errOut, code := p.run("tick")
	if code != 0 {
		t.Fatalf("board config wip = 1 with max_wip = 2: exit %d\nstdout=%s\nstderr=%s", code, out, errOut)
	}
}

func TestTickBusyWhenServeHoldsTheLock(t *testing.T) {
	p := newProject(t, plainSteps, nil)
	path, err := machine.LockPath()
	if err != nil {
		t.Fatal(err)
	}
	unhold := holdFlock(t, path)
	out, errOut, code := p.run("tick")
	if code != 0 || !strings.Contains(out, "tick already running") {
		t.Fatalf("held: exit %d\n%s%s", code, out, errOut)
	}
	unhold()
	if out, errOut, code := p.run("tick"); code != 0 || strings.Contains(out, "already running") {
		t.Fatalf("released: exit %d\n%s%s", code, out, errOut)
	}
}

// register writes boards.toml with exactly these entries.
func register(t *testing.T, entries ...boards.Board) {
	t.Helper()
	file, err := boards.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	reg := &boards.Registry{Path: file, Boards: entries}
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
}

func TestElsewhereIgnoresMissingBoards(t *testing.T) {
	r := activeBoard(t)
	broken := t.TempDir()
	write(t, filepath.Join(broken, ".berimbau", "board.toml"), "", 0o644)
	register(t, boards.Board{Path: r.root}, boards.Board{Path: filepath.Join(t.TempDir(), "gone")})
	if out, errOut, code := r.run("tick"); code != 0 || strings.Contains(out+errOut, "warning") {
		t.Fatalf("a missing board: exit %d\n%s%s", code, out, errOut)
	}
	register(t, boards.Board{Path: r.root}, boards.Board{Path: broken, Config: filepath.Join(broken, "no-such.toml")})
	out, errOut, code := r.run("tick")
	if !strings.Contains(out+errOut, "could not count the other boards") {
		t.Fatalf("an unreadable board did not warn: exit %d\n%s%s", code, out, errOut)
	}
}

func TestElsewhereSkipsThisBoardByRealPath(t *testing.T) {
	r := activeBoard(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.root, link); err != nil {
		t.Fatal(err)
	}
	// Were the board counted against itself through its link, the unreadable config
	// would make the tick warn.
	register(t, boards.Board{Path: link, Config: filepath.Join(t.TempDir(), "no-such.toml")})
	if out, errOut, code := r.run("tick"); strings.Contains(out+errOut, "could not count") {
		t.Fatalf("the board was counted against itself: exit %d\n%s%s", code, out, errOut)
	}
}

func TestStatusAllCountsSymlinkedBoardOnce(t *testing.T) {
	r := activeBoard(t)
	r.ok("add", "x")
	r.ok("tick")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.root, link); err != nil {
		t.Fatal(err)
	}
	register(t, boards.Board{Path: r.root}, boards.Board{Path: link})
	var v struct {
		Machine *struct{ Used, WIP int }
		Boards  []any
	}
	if err := json.Unmarshal([]byte(r.ok("status", "--all", "--json")), &v); err != nil || v.Machine == nil {
		t.Fatalf("%+v %v", v, err)
	}
	if len(v.Boards) != 1 || v.Machine.Used != 1 {
		t.Fatalf("%d boards, machine.used %d; want 1 and 1", len(v.Boards), v.Machine.Used)
	}
}

func TestMachineUsedSkipsSelfThroughSymlink(t *testing.T) {
	r := activeBoard(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.root, link); err != nil {
		t.Fatal(err)
	}
	// The registry names the real root with an unreadable config; the board is opened
	// through its link. Counted against itself, the tick would warn.
	register(t, boards.Board{Path: r.root, Config: filepath.Join(t.TempDir(), "no-such.toml")})
	t.Chdir(link)
	if out, errOut, code := r.run("tick"); strings.Contains(out+errOut, "could not count") {
		t.Fatalf("the board was counted against itself: exit %d\n%s%s", code, out, errOut)
	}
}

func TestOpenCheckedFoldsBoardErr(t *testing.T) {
	r := activeBoard(t)
	newRepo := func(root string) flow.Repo { return gitrepo.New(root) }
	if e, err := cli.OpenChecked(r.root, "", newRepo, false); err != nil || e == nil {
		t.Fatalf("good board: %v %v", e, err)
	}
	if _, err := cli.OpenChecked(r.root, filepath.Join(t.TempDir(), "no-such.toml"), newRepo, false); err == nil {
		t.Fatal("a config that does not load gave no error")
	}
	write(t, filepath.Join(r.root, ".berimbau", "board.toml"), "not toml [", 0o644)
	if e, err := cli.OpenChecked(r.root, "", newRepo, false); err == nil || e != nil {
		t.Fatalf("broken board.toml: %v %v", e, err)
	}
}

func TestStatusAllMissingBoardStillListed(t *testing.T) {
	r := activeBoard(t)
	gone := filepath.Join(t.TempDir(), "gone")
	register(t, boards.Board{Path: r.root}, boards.Board{Path: gone})
	s := statusAll(t, r)
	if len(s.Boards) != 2 || !s.Boards[1].Missing || s.Boards[1].Path != gone {
		t.Fatalf("%+v", s)
	}
}

func holdFlock(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := openLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return func() { f.Close() }
}

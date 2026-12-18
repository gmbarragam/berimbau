package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
	"berimbau/internal/flow/gitrepo"
)

func noSleep(context.Context, time.Duration) {}

func fixed(paths ...string) func() (*boards.Registry, error) {
	r := &boards.Registry{}
	for _, p := range paths {
		r.Boards = append(r.Boards, boards.Board{Path: p})
	}
	return func() (*boards.Registry, error) { return r, nil }
}

// serve runs the command through Main.
func serve(args ...string) (stdout, stderr string, code int) {
	var out, errb bytes.Buffer
	code = cli.Main(append([]string{"serve"}, args...), strings.NewReader(""), &out, &errb, gitrepo.New)
	return out.String(), errb.String(), code
}

func tickFile(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".berimbau", "runs", "serve-tick"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestServeKeepsGoingAfterAFailingBoard(t *testing.T) {
	var seen ticks
	var errb bytes.Buffer
	code := cli.ServeLoop(context.Background(), time.Second, true, fixed("/a", "/b", "/c"),
		func(b boards.Board) error {
			seen.add(b.Path)
			if b.Path == "/b" {
				return errors.New("boom")
			}
			return nil
		}, noSleep, &errb)
	if ticked := seen.sorted(); code != 1 || !reflect.DeepEqual(ticked, []string{"/a", "/b", "/c"}) {
		t.Fatalf("exit %d, ticked %v", code, ticked)
	}
	if !strings.Contains(errb.String(), "berimbau serve: /b: boom") {
		t.Fatalf("stderr:\n%s", errb.String())
	}
}

func TestServeKeepsGoingPastAMissingBoard(t *testing.T) {
	rs := two(t)
	gone := filepath.Join(t.TempDir(), "gone")
	file, _ := boards.DefaultPath()
	if _, err := boards.AddReport(file, gone); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := serve("--once")
	if code != 1 || !strings.Contains(errOut, gone+": missing (no .berimbau/ there)") {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	for _, r := range rs {
		if got := tickFile(t, r.root); got != "ok\n" {
			t.Errorf("%s: serve-tick %q", r.root, got)
		}
	}
}

func TestServeTicksSymlinkedBoardOnce(t *testing.T) {
	r := activeBoard(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(r.root, link); err != nil {
		t.Fatal(err)
	}
	register(t, boards.Board{Path: r.root}, boards.Board{Path: link})
	opened := 0
	var out, errb bytes.Buffer
	code := cli.Main([]string{"serve", "--once"}, strings.NewReader(""), &out, &errb, func(root string) flow.Repo {
		opened++
		return gitrepo.New(root)
	})
	if code != 0 || opened != 1 {
		t.Fatalf("exit %d, board opened %d times (want 1):\n%s", code, opened, errb.String())
	}
}

func TestServeTicksEveryBoardOncePerPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var seen ticks
	var slept []time.Duration
	code := cli.ServeLoop(ctx, 7*time.Second, false, fixed("/a", "/b"),
		func(b boards.Board) error { seen.add(b.Path); return nil },
		func(_ context.Context, d time.Duration) {
			// A board still ticking is skipped, so the pass waits for this one's ticks.
			for end := time.Now().Add(serveBound); len(seen.sorted()) < 2*(len(slept)+1) && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			slept = append(slept, d)
			if len(slept) == 2 {
				cancel()
			}
		}, &bytes.Buffer{})
	if ticked := seen.sorted(); code != 0 || !reflect.DeepEqual(ticked, []string{"/a", "/a", "/b", "/b"}) {
		t.Fatalf("exit %d, ticked %v", code, ticked)
	}
	if !reflect.DeepEqual(slept, []time.Duration{7 * time.Second, 7 * time.Second}) {
		t.Fatalf("slept %v", slept)
	}
}

func TestServeReportsAPanickingBoardAndTicksTheOthers(t *testing.T) {
	var seen ticks
	var stderr bytes.Buffer
	code := cli.ServeLoop(context.Background(), time.Second, true, fixed("/a", "/b", "/c"),
		func(b boards.Board) error {
			if b.Path == "/b" {
				panic("ids: ulid: time too big")
			}
			seen.add(b.Path)
			return nil
		}, noSleep, &stderr)
	if ticked := seen.sorted(); code == 0 || !reflect.DeepEqual(ticked, []string{"/a", "/c"}) {
		t.Fatalf("exit %d, ticked %v", code, ticked)
	}
	if out := stderr.String(); !strings.Contains(out, "/b") || !strings.Contains(out, "time too big") {
		t.Fatalf("stderr does not name the board and the panic: %q", out)
	}
}

func TestServeReloadsRegistry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "boards.toml")
	if _, err := boards.AddReport(path, "/a"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var seen ticks
	n := 0
	cli.ServeLoop(ctx, time.Second, false, func() (*boards.Registry, error) { return boards.Load(path) },
		func(b boards.Board) error { seen.add(b.Path); return nil },
		func(context.Context, time.Duration) {
			// The pass's ticks end first: a board still ticking would be skipped.
			for end := time.Now().Add(serveBound); len(seen.sorted()) < n+1 && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			if n++; n == 1 {
				boards.AddReport(path, "/b")
			} else {
				cancel()
			}
		}, &bytes.Buffer{})
	if ticked, want := seen.sorted(), []string{"/a", "/a", "/b"}; !reflect.DeepEqual(ticked, want) {
		t.Fatalf("ticked %v, want %v", ticked, want)
	}
}

func TestServeEmptyOrBadRegistry(t *testing.T) {
	tick := func(boards.Board) error { t.Fatal("ticked a board"); return nil }
	// pass runs the loop until its second sleep.
	pass := func(load func() (*boards.Registry, error)) (code, slept int, stderr string) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var errb bytes.Buffer
		code = cli.ServeLoop(ctx, time.Second, false, load, tick, func(context.Context, time.Duration) {
			if slept++; slept == 2 {
				cancel()
			}
		}, &errb)
		return code, slept, errb.String()
	}
	if code, slept, errOut := pass(fixed()); code != 0 || slept != 2 || !strings.Contains(errOut, "no boards registered") {
		t.Fatalf("empty: exit %d, slept %d:\n%s", code, slept, errOut)
	}
	bad := func() (*boards.Registry, error) { return nil, errors.New("boards: unreadable") }
	if code, slept, errOut := pass(bad); code != 0 || slept != 2 || !strings.Contains(errOut, "unreadable") {
		t.Fatalf("bad: exit %d, slept %d:\n%s", code, slept, errOut)
	}
	var errb bytes.Buffer
	if code := cli.ServeLoop(context.Background(), time.Second, true, bad, tick, noSleep, &errb); code != 1 {
		t.Fatalf("bad --once: exit %d", code)
	}
	if code := cli.ServeLoop(context.Background(), time.Second, true, fixed(), tick, noSleep, &errb); code != 0 {
		t.Fatalf("empty --once: exit %d", code)
	}
}

func TestServeUsesTheBoardsConfig(t *testing.T) {
	a := newRepo(t)
	machine := os.Getenv("BERIMBAU_CONFIG")
	storeY, storeX := t.TempDir(), t.TempDir()
	ident := "identity = \"github:ana\"\nmachine = \"laptop\"\n"
	write(t, machine, ident+"[store]\nkind = \"file\"\nroot = \""+storeY+"\"\n", 0o644)
	a.ok("init", "--runner", "none")
	a.publish()
	a.ok("add", "--no-take", "card in a")

	b := another(t)
	other := filepath.Join(t.TempDir(), "other.toml")
	write(t, other, ident+"[store]\nkind = \"file\"\nroot = \""+storeX+"\"\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", other)
	b.ok("init", "--runner", "none")
	b.publish()
	b.ok("add", "--no-take", "card in b")
	// A bad value is an error that names the config it came from.
	write(t, other, ident+"kill_grace = \"soon\"\n[store]\nkind = \"file\"\nroot = \""+storeX+"\"\n", 0o644)
	t.Setenv("BERIMBAU_CONFIG", machine)

	reg := registry(t)
	reg.Add(b.root)
	reg.Boards[len(reg.Boards)-1].Config = other
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := serve("--once")
	if code != 1 || !strings.Contains(errOut, b.root+": ") || !strings.Contains(errOut, other) {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	if got := tickFile(t, a.root); got != "ok\n" {
		t.Errorf("a: serve-tick %q", got)
	}
	if got := tickFile(t, b.root); !strings.HasPrefix(got, "error: ") || !strings.Contains(got, other) {
		t.Errorf("b: serve-tick %q", got)
	}
	// Each card lives in its own store.
	if out := a.ok("status"); !strings.Contains(out, "card in a") || strings.Contains(out, "card in b") {
		t.Errorf("a's store:\n%s", out)
	}
	t.Chdir(b.root)
	t.Setenv("BERIMBAU_CONFIG", other)
	write(t, other, ident+"[store]\nkind = \"file\"\nroot = \""+storeX+"\"\n", 0o644)
	if out := b.ok("status"); !strings.Contains(out, "card in b") || strings.Contains(out, "card in a") {
		t.Errorf("b's store:\n%s", out)
	}
}

func TestServeStopsOnSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var seen ticks
	code := cli.ServeLoop(ctx, time.Second, false, fixed("/a", "/b"),
		func(b boards.Board) error { seen.add(b.Path); cancel(); return nil },
		// The signal may come after the pass has started its ticks: the sleep then ends at once.
		func(ctx context.Context, _ time.Duration) { <-ctx.Done() }, &bytes.Buffer{})
	// Both ticks may already have started; none starts after the signal.
	if ticked := seen.sorted(); code != 0 || len(ticked) == 0 || len(ticked) > 2 {
		t.Fatalf("exit %d, ticked %v", code, ticked)
	}
}

func TestServeWritesTickFile(t *testing.T) {
	r := newRepo(t)
	r.ok("init", "--runner", "none")
	if _, errOut, code := serve("--once"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	if got := tickFile(t, r.root); got != "ok\n" {
		t.Fatalf("serve-tick %q", got)
	}
	r.put(".berimbau/board.toml", "this is not toml [[[\n")
	if _, _, code := serve("--once"); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got := tickFile(t, r.root); !strings.HasPrefix(got, "error: ") || strings.Count(got, "\n") != 1 {
		t.Fatalf("serve-tick %q", got)
	}
}

func TestServeFlags(t *testing.T) {
	newRepo(t)
	_, errOut, code := serve("--interval", "0s")
	if code != 1 || !strings.Contains(errOut, "minimum") {
		t.Fatalf("--interval 0s: exit %d:\n%s", code, errOut)
	}
	_, errOut, code = serve("extra")
	if code != 1 || !strings.Contains(errOut, "usage: berimbau serve") {
		t.Fatalf("extra: exit %d:\n%s", code, errOut)
	}
	if _, errOut, code = serve("--once", "--interval", "5s"); code != 0 {
		t.Fatalf("--once --interval 5s: exit %d:\n%s", code, errOut)
	}
}

func TestServeWritesServeJSON(t *testing.T) {
	newRepo(t)
	if _, errOut, code := serve("--once"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, errOut)
	}
	file, _ := boards.DefaultPath()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(file), "serve.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		PID             int
		Version, Commit string
	}
	if err := json.Unmarshal(data, &got); err != nil || got.PID != os.Getpid() ||
		got.Version != engine.Version || got.Commit != engine.Commit {
		t.Fatalf("serve.json %s: %+v, %v", data, got, err)
	}
}

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
)

// ticks records the boards a fake tick saw: boards tick at the same time, so it is
// locked and its list comes sorted.
type ticks struct {
	mu    sync.Mutex
	paths []string
}

func (k *ticks) add(p string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.paths = append(k.paths, p)
}

func (k *ticks) sorted() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := slices.Clone(k.paths)
	slices.Sort(out)
	return out
}

// serveBound is how long a test waits for a tick that must not be held up.
const serveBound = 5 * time.Second

func TestServeTicksBoardsAtTheSameTime(t *testing.T) {
	t.Parallel()
	block, started := make(chan struct{}), make(chan string, 3)
	done := make(chan int, 1)
	go func() {
		done <- cli.ServeLoop(context.Background(), time.Second, true, fixed("/a", "/b", "/c"),
			func(b boards.Board) error {
				started <- b.Path
				if b.Path == "/a" {
					<-block
				}
				return nil
			}, noSleep, &bytes.Buffer{})
	}()
	seen := map[string]bool{}
	for range 3 {
		select {
		case p := <-started:
			seen[p] = true
		case <-time.After(serveBound):
			close(block)
			t.Fatalf("only %v started while /a was blocked", seen)
		}
	}
	select {
	case <-done:
		t.Fatal("--once returned before the slow board did")
	case <-time.After(50 * time.Millisecond):
	}
	close(block)
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
}

func TestServeOnceWaitsForEveryBoard(t *testing.T) {
	t.Parallel()
	var finished atomic.Bool
	code := cli.ServeLoop(context.Background(), time.Second, true, fixed("/a", "/b"),
		func(b boards.Board) error {
			if b.Path == "/a" {
				time.Sleep(100 * time.Millisecond)
				finished.Store(true)
			}
			return nil
		}, noSleep, &bytes.Buffer{})
	if !finished.Load() {
		t.Fatal("--once returned before the slow board did")
	}
	if code != 0 {
		t.Fatalf("exit %d, want 0 when every board is ok", code)
	}
}

func TestServeOnceFailsWhenTheSlowBoardFails(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func() error{
		"error": func() error { return errors.New("late") },
		"panic": func() error { panic("late") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var errb bytes.Buffer
			code := cli.ServeLoop(context.Background(), time.Second, true, fixed("/a", "/b"),
				func(b boards.Board) error {
					if b.Path == "/a" {
						time.Sleep(50 * time.Millisecond)
						return fail()
					}
					return nil
				}, noSleep, &errb)
			if code != 1 || !strings.Contains(errb.String(), "berimbau serve: /a: ") {
				t.Fatalf("exit %d:\n%s", code, errb.String())
			}
		})
	}
}

func TestServeSkipsABoardStillTicking(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	block := make(chan struct{})
	var a, b atomic.Int32
	passes := 0
	// A serial loop never leaves /a's tick: the safety below lets it end.
	unblock := sync.OnceFunc(func() { close(block) })
	safety := time.AfterFunc(serveBound, unblock)
	defer safety.Stop()
	cli.ServeLoop(ctx, time.Second, false, fixed("/a", "/b"),
		func(bd boards.Board) error {
			if bd.Path == "/a" {
				a.Add(1)
				<-block
				return nil
			}
			b.Add(1)
			return nil
		},
		func(context.Context, time.Duration) {
			// Wait for the quick board of this pass to have ticked.
			for end := time.Now().Add(serveBound); int(b.Load()) <= passes && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			if passes++; passes == 2 {
				cancel()
				unblock()
			}
		}, &bytes.Buffer{})
	if a.Load() != 1 || b.Load() != 2 {
		t.Fatalf("/a ticked %d times, /b %d; want 1 and 2", a.Load(), b.Load())
	}
}

func TestServeStopWaitsForTicksInFlight(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	release, started := make(chan struct{}), make(chan struct{})
	var ended atomic.Bool
	done := make(chan int, 1)
	go func() {
		done <- cli.ServeLoop(ctx, time.Second, false, fixed("/a"),
			func(boards.Board) error {
				close(started)
				<-release
				ended.Store(true)
				return nil
			}, func(ctx context.Context, _ time.Duration) { <-ctx.Done() }, &bytes.Buffer{})
	}()
	<-started
	cancel()
	select {
	case <-done:
		t.Fatal("serve returned with a tick in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if code := <-done; code != 0 || !ended.Load() {
		t.Fatalf("exit %d, tick ended %v", code, ended.Load())
	}
}

func TestServeErrorLinesDoNotInterleave(t *testing.T) {
	t.Parallel()
	var paths []string
	for i := range 40 {
		paths = append(paths, "/board"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	var errb bytes.Buffer
	code := cli.ServeLoop(context.Background(), time.Second, true, fixed(paths...),
		func(b boards.Board) error { return errors.New("failed " + strings.Repeat("x", 200)) }, noSleep, &errb)
	lines := strings.Split(strings.TrimSpace(errb.String()), "\n")
	if code != 1 || len(lines) != len(paths) {
		t.Fatalf("exit %d, %d lines for %d boards", code, len(lines), len(paths))
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "berimbau serve: /board") || !strings.HasSuffix(l, strings.Repeat("x", 200)) {
			t.Fatalf("a line is not whole: %q", l)
		}
	}
}

func TestFetchClockDueIsSafeConcurrently(t *testing.T) {
	t.Parallel()
	due := cli.FetchDue(time.Now)
	var wg sync.WaitGroup
	var yes atomic.Int32
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if due("/a") {
				yes.Add(1)
			}
		}()
	}
	wg.Wait()
	if yes.Load() != 1 {
		t.Fatalf("due was true %d times within the interval, want once", yes.Load())
	}
}

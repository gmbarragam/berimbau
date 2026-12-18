package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/engine"
	"berimbau/internal/flow"
)

const gated = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"review\"\n\n[[step]]\nid = \"review\"\ngate = \"human\"\n"

// TestTickWatchRunsToTheGateAndToDone: with real supervisors, a watch ends by itself
// when the card parks at its gate, and again when it is done after the approval.
func TestTickWatchRunsToTheGateAndToDone(t *testing.T) {
	p := newProject(t, gated, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "hello")

	out, errOut, code := p.run("tick", "--watch", "--interval", "1s")
	if code != 0 || !strings.Contains(out, "launch ok") || !strings.Contains(out, "park: awaiting_human (gate)") ||
		!strings.Contains(errOut, "nothing taken here waits on the engine") {
		t.Fatalf("watch to the gate: exit %d\n%s\n%s", code, out, errOut)
	}
	if got := strings.Count(out, "park: awaiting_human"); got != 1 {
		t.Errorf("the park line was printed %d times:\n%s", got, out)
	}
	var view card
	p.ok(&view, "card", c.ID)
	if view.Status != "awaiting_human" || view.Step != "review" {
		t.Fatalf("card = %+v", view)
	}

	p.ok(&view, "ok", c.ID)
	out, errOut, code = p.run("tick", "--watch", "--interval", "1s")
	p.ok(&view, "card", c.ID)
	if code != 0 || view.Status != "done" {
		t.Fatalf("watch after ok: exit %d, card %+v\n%s\n%s", code, view, out, errOut)
	}
}

// watchForever runs `tick --watch --forever` with a fake clock: each pause is short,
// for the real supervisors, then step looks at what the watch printed so far; once it
// returns true the process gets a SIGTERM. A watch that never gets there fails.
func (p *project) watchForever(step func(n int, out, errOut string) (stop bool)) (stdout, stderr string, code int) {
	p.t.Helper()
	var out, errb bytes.Buffer
	n := 0
	restore := cli.SetPause(func(ctx context.Context, _ time.Duration) {
		time.Sleep(20 * time.Millisecond)
		n++
		stop := step(n, out.String(), errb.String())
		if n == 1000 && !stop {
			p.t.Errorf("the watch never got there:\n%s\n%s", out.String(), errb.String())
			stop = true
		}
		if !stop {
			return
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			p.t.Fatal(err)
		}
		<-ctx.Done()
	})
	defer restore()
	code = cli.Main([]string{"tick", "--watch", "--forever"}, p.in, &out, &errb, func(string) flow.Repo { return p.fake })
	return out.String(), errb.String(), code
}

const (
	idleSays   = "berimbau tick: idle:"
	resumeSays = "berimbau tick: resuming:"
)

// TestTickWatchForeverTicksABackWhileIdle: the watch that went idle at the gate sees
// a back and runs the card to the gate again.
func TestTickWatchForeverTicksABackWhileIdle(t *testing.T) {
	p := newProject(t, gated, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "hello")

	rejected := false
	out, errOut, code := p.watchForever(func(_ int, _, errOut string) bool {
		idle := strings.Count(errOut, idleSays)
		if idle == 1 && !rejected {
			rejected = true
			if _, e, code := p.run("back", c.ID, "redo", "--to", "plan"); code != 0 {
				t.Fatalf("back: exit %d\n%s", code, e)
			}
		}
		return idle == 2
	})
	if code != 0 || strings.Count(out, "launch ok") != 2 || strings.Count(out, "park: awaiting_human (gate)") != 2 {
		t.Errorf("exit %d, stdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if strings.Count(errOut, resumeSays) != 1 || strings.Count(errOut, idleSays) != 2 {
		t.Errorf("want one resume line and two idle lines:\n%s", errOut)
	}
	var view card
	p.ok(&view, "card", c.ID)
	if view.Status != "awaiting_human" || view.Step != "review" {
		t.Errorf("card = %+v", view)
	}
}

func TestTickWatchForeverSignalWhileIdleExitsZero(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	p.run("add", "--no-take", "not taken")
	_, errOut, code := p.watchForever(func(int, string, string) bool { return true })
	if code != 0 || !strings.Contains(errOut, idleSays) || !strings.Contains(errOut, "stopped") || strings.Contains(errOut, resumeSays) {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestTickWatchForeverPicksUpANewlyTakenCard(t *testing.T) {
	p := newProject(t, gated, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	out, errOut, code := p.watchForever(func(n int, out, _ string) bool {
		if n == 1 {
			if _, e, code := p.run("add", "later"); code != 0 {
				t.Fatalf("new: exit %d\n%s", code, e)
			}
		}
		return strings.Contains(out, "park: awaiting_human (gate)")
	})
	if code != 0 || !strings.Contains(out, "launch ok") || strings.Count(errOut, resumeSays) != 1 {
		t.Errorf("exit %d, stdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
}

// TestTickWatchForeverKeepsTickingAHeldRun: a hold on a card whose run is still going
// does not make the watch idle, since collect, timeout and kill act under a hold.
func TestTickWatchForeverKeepsTickingAHeldRun(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": "exec sleep 30"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "long")

	var held card
	out, errOut, code := p.watchForever(func(n int, _, _ string) bool {
		p.fake.SetDirty(true)
		if n < 5 {
			return false
		}
		p.ok(&held, "card", c.ID)
		return true
	})
	if held.Status != "running" || held.Hold == nil || held.Hold.Reason != "flow_dirty" {
		t.Fatalf("the card was not a held run: %+v", held)
	}
	if code != 0 || strings.Contains(errOut, idleSays) {
		t.Errorf("exit %d, stdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	p.fake.SetDirty(false)
	var view card
	p.ok(&view, "card", c.ID)
	if view.Status != "running" {
		t.Errorf("after the signal the card is %s, want running: the agent must keep going", view.Status)
	}
	if _, errOut, code := p.run("stop", c.ID); code != 0 {
		t.Fatalf("stop: exit %d\n%s", code, errOut)
	}
}

// TestTickWatchStopsWithNothingToWatch:with no card taken here, or one that waits on
// a person, it returns at once and says so.
func TestTickWatchStopsWithNothingToWatch(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	start := time.Now()
	for i, args := range [][]string{{"tick", "--watch"}, {"add", "--no-take", "not taken"}, {"tick", "--watch"}} {
		out, errOut, code := p.run(args...)
		if code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
		if args[0] == "tick" && (!strings.Contains(errOut, "nothing taken here waits on the engine") || !strings.Contains(errOut, "--forever")) {
			t.Errorf("run %d: stderr %q", i, errOut)
		}
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the watch slept although nothing waited on the engine")
	}
}

func TestTickWatchRefusesBadFlags(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	for _, args := range [][]string{{"tick", "--watch", "--interval", "100ms"}, {"tick", "--interval", "5s"}, {"tick", "--forever"}} {
		if out, errOut, code := p.run(args...); code != 1 || out != "" || !strings.Contains(errOut, "usage: berimbau tick") {
			t.Errorf("%v: exit %d, %q, %q", args, code, out, errOut)
		}
	}
}

func TestTickWatchStopsAtOnceWhenTheBoardDoesNotLoad(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	write(t, filepath.Join(p.root, ".berimbau", "board.toml"), "[[step]]\nid = \"Bad Id\"\n", 0o644)
	if _, errOut, code := p.run("tick", "--watch", "--forever"); code != 1 || !strings.Contains(errOut, "board") {
		t.Errorf("exit %d, %q", code, errOut)
	}
}

// cutShortProject is a taken card whose board needs more acts than one tick does.
func cutShortProject(t *testing.T) (*project, card) {
	t.Helper()
	var board strings.Builder
	for i := range 7 {
		fmt.Fprintf(&board, "[[step]]\nid = \"s%d\"\nenter = [{ check = \"ready\" }]\n", i)
		if i < 6 {
			fmt.Fprintf(&board, "next = \"s%d\"\n", i+1)
		}
	}
	p := newProject(t, board.String(), map[string]string{"checks/ready": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "long")
	return p, c
}

// TestTickWatchCutShortIsQuiet: the watch goes on by itself, so it does not say that
// the next tick will.
func TestTickWatchCutShortIsQuiet(t *testing.T) {
	for _, format := range [][]string{nil, {"--json"}} {
		p, c := cutShortProject(t)
		out, errOut, code := p.run(append([]string{"tick", "--watch", "--interval", "1s"}, format...)...)
		if code != 0 || strings.Contains(out+errOut, "stopped after") {
			t.Errorf("watch %v: exit %d, want 0 and no warning\n%s\n%s", format, code, out, errOut)
		}
		var view card
		p.ok(&view, "card", c.ID)
		if view.Status != "done" {
			t.Errorf("watch %v: card = %+v, want done", format, view)
		}
	}
}

// TestTickWatchReleasesTheWorkspaceOfACutShortTurn: a turn can stop at MaxActs on the very
// act that ends the card, before its workspace is released. The watch runs the tick that
// releases it. The chain lengths put that act at every place around the bound.
func TestTickWatchReleasesTheWorkspaceOfACutShortTurn(t *testing.T) {
	for steps := engine.MaxActs - 6; steps <= engine.MaxActs; steps++ {
		t.Run(fmt.Sprintf("%d steps", steps), func(t *testing.T) {
			var board strings.Builder
			board.WriteString("workspace = \".berimbau/workspace\"\n[[step]]\nid = \"s0\"\nenter = [{ check = \"ready\" }]\n")
			for i := 1; i < steps; i++ {
				fmt.Fprintf(&board, "next = \"s%d\"\n[[step]]\nid = \"s%d\"\n", i, i)
			}
			p := newProject(t, board.String(), map[string]string{
				"checks/ready": "true",
				"workspace":    `d="$PWD/ws-$2"; case $1 in prepare) mkdir -p "$d"; echo "$d" ;; release) rmdir "$d" ;; esac`,
			})
			p.run("update", "--yes")
			var c card
			p.ok(&c, "add", "long")
			out, errOut, code := p.run("tick", "--watch", "--interval", "1s")
			var view card
			p.ok(&view, "card", c.ID)
			if code != 0 || view.Status != "done" {
				t.Fatalf("watch: exit %d, card %+v\n%s\n%s", code, view, out, errOut)
			}
			if left, _ := filepath.Glob(filepath.Join(p.root, "ws-*")); len(left) != 0 {
				t.Errorf("the watch ended with the done card's workspace still there: %v\n%s", left, out)
			}
		})
	}
}

func TestTickOnceSaysCutShort(t *testing.T) {
	const warning = "stopped after 16 acts; the next tick goes on"
	p, c := cutShortProject(t)
	if out, errOut, code := p.run("tick"); code != 0 || !strings.Contains(out, c.ID+"  warning: "+warning) {
		t.Errorf("tick: exit %d, want the warning\n%s\n%s", code, out, errOut)
	}
	p, _ = cutShortProject(t)
	var res struct {
		Cards []struct{ Warnings []string }
	}
	p.ok(&res, "tick")
	if len(res.Cards) != 1 || !slices.Equal(res.Cards[0].Warnings, []string{warning}) {
		t.Errorf("tick --json: cards = %+v, want the warning in warnings", res.Cards)
	}
}

// syncBuf is a buffer a test can read while Main writes to it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// idleWatch starts `tick --watch --forever --interval 10s` with the real sleep on a
// project with no taken card, and returns once it printed its idle line.
func idleWatch(t *testing.T) (p *project, out, errb *syncBuf, done chan int) {
	t.Helper()
	p = newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"ok\" }]\n", map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	out, errb, done = &syncBuf{}, &syncBuf{}, make(chan int, 1)
	go func() {
		done <- cli.Main([]string{"tick", "--watch", "--forever", "--interval", "10s"}, strings.NewReader(""), out, errb, func(string) flow.Repo { return p.fake })
	}()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(errb.String(), idleSays); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the watch never went idle:\n%s\n%s", out.String(), errb.String())
		}
	}
	return p, out, errb, done
}

// TestTickWatchForeverWakesOnTheWakeFile: a card taken while the watch sleeps its 10s
// interval is launched well before it ends, because add touches the wake file. The watch
// prints a pass only when the whole pass ends, agent run included, so the bound is half the
// interval: a loaded machine takes more than a second for that.
func TestTickWatchForeverWakesOnTheWakeFile(t *testing.T) {
	p, out, errb, done := idleWatch(t)
	if _, e, code := p.run("add", "x"); code != 0 {
		t.Fatalf("new: exit %d\n%s", code, e)
	}
	for end := time.Now().Add(5 * time.Second); !strings.Contains(out.String(), "launch ok"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			syscall.Kill(os.Getpid(), syscall.SIGTERM)
			<-done
			t.Fatalf("no launch within 5s of the wake:\n%s\n%s", out.String(), errb.String())
		}
	}
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	<-done
}

// TestTickWatchForeverStopsOnSignalDuringWakeSleep: SIGTERM ends the wake-aware sleep.
func TestTickWatchForeverStopsOnSignalDuringWakeSleep(t *testing.T) {
	_, _, errb, done := idleWatch(t)
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(errb.String(), "stopped") {
			t.Errorf("exit %d, stderr %q", code, errb.String())
		}
	case <-time.After(time.Second):
		t.Fatal("the watch did not stop within 1s of SIGTERM")
	}
}

// TestTickWatchSignalLeavesAgentsRunning: SIGTERM ends the watch with exit 0 while the
// agent it launched goes on, and the tick lock is free while the watch sleeps.
func TestTickWatchSignalLeavesAgentsRunning(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": "exec sleep 30"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "add", "long")

	var out, errb syncBuf
	done := make(chan int)
	go func() {
		done <- cli.Main([]string{"tick", "--watch", "--interval", "1s"}, strings.NewReader(""), &out, &errb, func(string) flow.Repo { return p.fake })
	}()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), "launch sleeper"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the watch never launched the agent:\n%s\n%s", out.String(), errb.String())
		}
	}
	time.Sleep(300 * time.Millisecond) // the watch is asleep now
	if manual, _, code := p.run("tick"); code != 0 || strings.Contains(manual, "already running") {
		t.Errorf("a tick while the watch sleeps: exit %d, %q", code, manual)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 || !strings.Contains(errb.String(), "stopped") {
			t.Errorf("exit %d, stderr %q", code, errb.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the watch did not stop on SIGTERM")
	}
	var view card
	p.ok(&view, "card", c.ID)
	if view.Status != "running" {
		t.Errorf("after the signal the card is %s, want running: the agent must keep going", view.Status)
	}
	if _, errOut, code := p.run("stop", c.ID); code != 0 {
		t.Fatalf("stop: exit %d\n%s", code, errOut)
	}
}

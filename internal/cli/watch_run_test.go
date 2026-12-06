package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"berimbau/internal/cli"
	"berimbau/internal/flow"
)

const gated = "[[step]]\nid = \"plan\"\nagents = [{ name = \"ok\" }]\nnext = \"review\"\n\n[[step]]\nid = \"review\"\ngate = \"human\"\n"

// TestTickWatchRunsToTheGateAndToDone: with real supervisors, a watch ends by itself
// when the card parks at its gate, and again when it is done after the approval.
func TestTickWatchRunsToTheGateAndToDone(t *testing.T) {
	p := newProject(t, gated, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "new", "hello", "--take")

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

	p.ok(&view, "approve", c.ID)
	out, errOut, code = p.run("tick", "--watch", "--interval", "1s")
	p.ok(&view, "card", c.ID)
	if code != 0 || view.Status != "done" {
		t.Fatalf("watch after approve: exit %d, card %+v\n%s\n%s", code, view, out, errOut)
	}
}

// TestTickWatchStopsWithNothingToWatch: with no card taken here, or one that waits on
// a person, it returns at once and says so.
func TestTickWatchStopsWithNothingToWatch(t *testing.T) {
	p := newProject(t, twoSteps, map[string]string{"agents/ok": "true"})
	p.run("update", "--yes")
	start := time.Now()
	for i, args := range [][]string{{"tick", "--watch"}, {"new", "not taken"}, {"tick", "--watch"}} {
		out, errOut, code := p.run(args...)
		if code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
		if args[0] == "tick" && !strings.Contains(errOut, "nothing taken here waits on the engine") {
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

// TestTickWatchSignalLeavesAgentsRunning: SIGTERM ends the watch with exit 0 while the
// agent it launched goes on, and the tick lock is free while the watch sleeps.
func TestTickWatchSignalLeavesAgentsRunning(t *testing.T) {
	p := newProject(t, "[[step]]\nid = \"work\"\nagents = [{ name = \"sleeper\" }]\n", map[string]string{"agents/sleeper": "exec sleep 30"})
	p.run("update", "--yes")
	var c card
	p.ok(&c, "new", "long", "--take")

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

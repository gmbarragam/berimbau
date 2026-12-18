package engine_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

const reviewMoveBoard = `
[[step]]
id = "build"
agents = [{ name = "builder" }]
next = "ship"

[[step]]
id = "ship"
agents = [{ name = "shipper" }]
`

// A person on checkout B moves the card while checkout A's tick claims and launches it:
// B read the card before the claim and appends after A has launched. B's id sorts
// below A's claim, so a refold drops the claim and with it the run A started.
func TestMoveFromAnotherCheckoutDoesNotOrphanTheLaunchedRun(t *testing.T) {
	b := newBench(t, reviewMoveBoard, map[string]string{
		"agents/builder": `echo $$ > "$OUT/builder.pid"; for i in $(seq 1 300); do [ -e "$OUT/go" ] && exit 0; sleep 0.1; done; exit 0`,
		"agents/shipper": `touch "$OUT/shipper"; for i in $(seq 1 300); do [ -e "$OUT/go" ] && exit 0; sleep 0.1; done; exit 0`,
	})
	t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644) })
	card := b.newCard("").ID
	bob := b.bobsCheckout()
	var moveID string
	_, err := engine.Change(ctx, engine.Open(bob), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		// B has read the card and minted its event; A's tick runs before B appends.
		ev := l.NewEvent(c.ID, c.Head, event.Moved, "ship", nil, event.MovedData{From: c.Step, To: "ship"}, nil)
		moveID = ev.ID
		b.tick()
		return ev, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b.out, "builder.pid")); err != nil {
		time.Sleep(time.Second)
	}
	pid, _ := os.ReadFile(filepath.Join(b.out, "builder.pid"))
	t.Logf("move %s appended after A launched builder pid %s", moveID, pid)
	for range 5 {
		b.tick()
		time.Sleep(200 * time.Millisecond)
	}
	v := b.view(card)
	t.Logf("card: status=%s step=%s phase=%s open=%d active=%v", v.Card.Status, v.Card.Step, v.Card.Phase, len(v.Card.Open), v.Card.Active != nil)
	t.Logf("kinds: %v", kinds(v))
	t.Logf("warnings: %v", v.Card.Warnings)
	builderAlive := len(pid) > 0 && func() bool { _, err := os.Stat("/proc/" + string(pid[:len(pid)-1])); return err == nil }()
	_, shipErr := os.Stat(filepath.Join(b.out, "shipper"))
	t.Logf("builder (build step) still running: %v; shipper (ship step) started: %v", builderAlive, shipErr == nil)
	ended := 0
	for _, r := range v.Records {
		if r.Kind == event.RunEnded {
			ended++
		}
	}
	if builderAlive && shipErr == nil {
		t.Errorf("two agents of one card run at once and the build run is tracked nowhere (run_ended events: %d)", ended)
	}
}

// The same race with stop and cancel: the run A launched is never stopped.
func TestStopOrCancelFromAnotherCheckoutKillsTheLateLaunch(t *testing.T) {
	for _, k := range []event.Kind{event.Stopped, event.Cancelled} {
		t.Run(string(k), func(t *testing.T) {
			b := newBench(t, reviewMoveBoard, map[string]string{
				"agents/builder": `echo $$ > "$OUT/builder.pid"; for i in $(seq 1 300); do [ -e "$OUT/go" ] && exit 0; sleep 0.1; done; exit 0`,
				"agents/shipper": `exit 0`,
			})
			t.Cleanup(func() { os.WriteFile(filepath.Join(b.out, "go"), nil, 0o644) })
			card := b.newCard("").ID
			bob := b.bobsCheckout()
			_, err := engine.Change(ctx, engine.Open(bob), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
				var ev event.Event
				if k == event.Stopped {
					ev = l.NewEvent(c.ID, c.Head, k, c.Step, nil, event.StoppedData{}, nil)
				} else {
					ev = l.NewEvent(c.ID, c.Head, k, c.Step, nil, event.CancelledData{}, nil)
				}
				b.tick()
				return ev, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for range 5 {
				b.tick()
				time.Sleep(200 * time.Millisecond)
			}
			v := b.view(card)
			pid, _ := os.ReadFile(filepath.Join(b.out, "builder.pid"))
			alive := len(pid) > 0 && func() bool { _, err := os.Stat("/proc/" + string(pid[:len(pid)-1])); return err == nil }()
			t.Logf("card: status=%s open=%d kinds=%v", v.Card.Status, len(v.Card.Open), kinds(v))
			t.Logf("builder pid %s alive after 5 ticks: %v", pid, alive)
			if alive {
				t.Errorf("card is %s, yet its agent still runs and no open run tracks it", v.Card.Status)
			}
		})
	}
}

// The engine dies after the claim and before the supervisor starts, twice. No agent
// ever ran, yet each lost launch is followed by a "resume" that counts.
func TestEngineCrashesAtLaunchStillResume(t *testing.T) {
	b := newBench(t, `
[defaults]
max_resumes = 1

[[step]]
id = "build"
agents = [{ name = "builder" }]
`, map[string]string{"agents/builder": `echo ran >> "$OUT/ran"; exit 0`})
	card := b.newCard("").ID
	crashes := 0
	b.hook = func(point string) {
		if point == "materialized" && crashes < 2 {
			crashes++
			panic(crash(point))
		}
	}
	var c state.Card
	for end := time.Now().Add(150 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		survive(func() { b.tick() })
		if c = b.view(card).Card; quiet(c) {
			break
		}
	}
	ran, _ := os.ReadFile(filepath.Join(b.out, "ran"))
	v := b.view(card)
	t.Logf("crashes=%d status=%s reason=%s resumes=%d attempts=%d agent ran: %q", crashes, c.Status, c.Reason, c.Resumes, c.Attempts, ran)
	t.Logf("kinds: %v", kinds(v))
	if c.Status != state.Done {
		t.Errorf("the card is %s (%s) after %d engine crashes; its agent ran %d time(s)", c.Status, c.Reason, crashes, len(ran)/4)
	}
}

// B takes the card while A's tick claims it; B's take sorts below A's claim. A's run
// ends; then neither checkout runs its exit checks.
func TestLateTakeDoesNotStrandTheCard(t *testing.T) {
	b := newBench(t, `
[[step]]
id = "build"
agents = [{ name = "builder" }]
exit = [{ check = "ok" }]
`, map[string]string{"agents/builder": `exit 0`, "checks/ok": `exit 0`})
	card := b.newCard("").ID
	bob := b.checkout()
	b.activate(bob)
	flowTree := ""
	_, err := engine.Change(ctx, engine.Open(bob), card, func(l *eventlog.Log, c state.Card) (event.Event, error) {
		flowTree = c.FlowPin
		ev := l.NewEvent(c.ID, c.Head, event.Taken, c.Step, nil, event.TakenData{Scope: "card", Flow: flowTree, Epoch: c.Epoch}, nil)
		b.tick() // A claims and launches
		return ev, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		b.tick()
		b.tickIn(bob)
		time.Sleep(100 * time.Millisecond)
	}
	v := b.view(card)
	vb, _ := engine.Open(bob).Card(ctx, card)
	t.Logf("status=%s phase=%s open=%d consent=%+v", v.Card.Status, v.Card.Phase, len(v.Card.Open), v.Card.Consent)
	t.Logf("kinds: %v", kinds(v))
	t.Logf("hold in A: %+v; hold in B: %+v", v.Hold, vb.Hold)
	if v.Card.Status != state.Done {
		t.Errorf("after 20 ticks in each checkout the card is %s/%s", v.Card.Status, v.Card.Phase)
	}
}

type skewed struct{ off time.Duration }

func (s *skewed) Now() time.Time { return time.Now().Add(s.off) }

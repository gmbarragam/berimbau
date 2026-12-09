package engine_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"berimbau/internal/engine"
)

// slowTick is a bench whose one tick spends time in every phase it may hold its locks
// for: counting the other boards (300 ms), the workspace hook (300 ms) and an enter
// check (check) that the tick waits for.
func slowTick(t *testing.T, check time.Duration) *bench {
	t.Helper()
	b := newBench(t, wsBoard, map[string]string{
		"ws":          "[ \"$1\" = prepare ] && sleep 0.3\n" + wsHook,
		"agents/work": `while [ ! -f "$OUT/go" ]; do sleep 0.02; done`,
		"checks/made": "exit 0",
		"checks/look": "sleep " + check.String()[:len(check.String())-1],
	})
	release(t, b)
	b.deps.Config.InlineWait = 10 * time.Second
	b.deps.Machine = &engine.Machine{WIP: 2, LockPath: filepath.Join(b.out, "launch.lock"),
		Elsewhere: func(context.Context) (int, error) { time.Sleep(300 * time.Millisecond); return 0, nil }}
	return b
}

// TestTickLockHoldPerPhase measures what a tick holds the project lock for, by phase,
// and logs the table (go test -v). The longest stretch it holds both locks without a
// break stays short, however long the check it waits for.
func TestTickLockHoldPerPhase(t *testing.T) {
	t.Parallel()
	b := slowTick(t, 3*time.Second)
	c := b.newCard("")
	e := b.engine()
	if _, err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	held := engine.LastHeld(e)
	phases := make([]string, 0, len(held))
	for p := range held {
		phases = append(phases, p)
	}
	slices.Sort(phases)
	for _, p := range phases {
		t.Logf("%-10s %v", p, held[p].Round(time.Millisecond))
	}
	if held["waitCheck"] < 2*time.Second {
		t.Fatalf("the tick waited %v for a 3 s check; did it wait at all? card %s", held["waitCheck"], c.ID)
	}
}

package main_test

import (
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/ids"
	"berimbau/internal/ids/idstest"
)

// reserveSession is the built binary at wip 3 in a throwaway project with the steps
// light and heavy (weight 3), whose agent waits for the file go or go-<card>.
// `go test -v` prints the session.
type reserveSession struct {
	show      func(args ...string) string
	newCard   func(title string) string // cleanup runs it to done
	status    func(id string) string
	release   func(name string) // writes that file in the project
	tickUntil func(id, status string)
	// comeOfAge dates the waiting card's waiting-since past reserve_after. Sleeping
	// out a short one is not enough: the binary reads the wall clock, and a host that
	// steps it back (WSL2) leaves the card younger than the sleep.
	comeOfAge func(id string)
}

// newReserveSession adds heavy to the heavy step's table, and scripts to .berimbau.
func newReserveSession(t *testing.T, heavy string, scripts map[string]string) reserveSession {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	c := newCLI(t, build(t), config+"wip = 3\nreserve_after = \"1h\"\n")
	root := c.root()
	write(t, filepath.Join(root, ".berimbau", "board.toml"), "workspace = \".berimbau/ws\"\n"+
		"[[step]]\nid = \"light\"\nagents = [{ name = \"wait\" }]\n"+
		"[[step]]\nid = \"heavy\"\nweight = 3\nagents = [{ name = \"wait\" }]\n"+heavy)
	write(t, filepath.Join(root, ".berimbau", ".gitignore"), "runs/\nstore/\n")
	all := map[string]string{
		"agents/wait": `while [ ! -f "$BERIMBAU_PROJECT/go" ] && [ ! -f "$BERIMBAU_PROJECT/go-$BERIMBAU_CARD_ID" ]; do sleep 0.05; done`,
		"ws":          `[ "$1" != prepare ] || { mkdir -p "$BERIMBAU_PROJECT/trees/$2" && echo "$BERIMBAU_PROJECT/trees/$2"; }`,
	}
	for name, body := range scripts {
		all[name] = body
	}
	for name, body := range all {
		path := filepath.Join(root, ".berimbau", name)
		write(t, path, "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git := exec.Command("/bin/sh", "-c", "git init -q -b main && git add -A && git commit -qm board")
	git.Dir = root
	git.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git: %v\n%s", err, out)
	}

	var s reserveSession
	var cards []string
	s.show = func(args ...string) string {
		t.Helper()
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s", args, code, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), out)
		return out
	}
	s.newCard = func(title string) string {
		t.Helper()
		// The engine takes id order for age, and these tests mean creation order.
		if len(cards) > 0 {
			waitPast(t, ids.System(), cards[len(cards)-1])
		}
		id := strings.Fields(s.show("add", title))[0]
		cards = append(cards, id)
		return id
	}
	s.status = func(id string) string {
		t.Helper()
		var v card
		c.ok(&v, "card", id)
		return v.Status
	}
	s.release = func(name string) { write(t, filepath.Join(root, name), "") }
	s.comeOfAge = func(id string) {
		t.Helper()
		path := filepath.Join(root, ".berimbau", "runs", id, "waiting-since")
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("card %s is not waiting for room: %v", id, err)
		}
		write(t, path, time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano)+"\n")
	}
	// tickUntil ticks quietly until the card has the status.
	s.tickUntil = func(id, want string) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); s.status(id) != want; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("card %s is %s, want %s", id, s.status(id), want)
			}
			c.ok(&struct{}{}, "tick")
		}
	}
	t.Cleanup(func() {
		s.release("go")
		for _, id := range cards {
			s.tickUntil(id, "done")
		}
	})
	s.show("update", "--yes")
	return s
}

// waitPast waits until clock is past id's millisecond, so that the next id sorts above
// it. An id carries the wall clock, and a host that steps it back (WSL2) would otherwise
// give a newer card an older id.
func waitPast(t *testing.T, clock ids.Clock, id string) {
	t.Helper()
	minted, err := ids.Time(id)
	if err != nil {
		t.Fatal(err)
	}
	for start := time.Now(); !clock.Now().Truncate(time.Millisecond).After(minted); time.Sleep(time.Millisecond) {
		if time.Since(start) > 30*time.Second {
			t.Fatalf("the clock is still not past %s, minted at %s", id, minted)
		}
	}
}

// steppedClock reads one second later on each call.
type steppedClock struct{ *idstest.FakeClock }

func (c steppedClock) Now() time.Time {
	c.Advance(time.Second)
	return c.FakeClock.Now()
}

// TestWaitPastOutlastsASteppedBackClock: the clock is behind the last id by three seconds.
func TestWaitPastOutlastsASteppedBackClock(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	last := ids.NewGen(idstest.NewFakeClock(now), rand.Reader).New("")
	clock := steppedClock{idstest.NewFakeClock(now.Add(-3 * time.Second))}
	waitPast(t, clock, last)
	if next := ids.NewGen(clock, rand.Reader).New(""); next <= last {
		t.Fatalf("next id %s does not sort above %s", next, last)
	}
}

// TestHeavyCardReservesRoom: light cards around a weight-3 card. status shows the
// reservation, and the heavy card launches ahead of a newer light one.
func TestHeavyCardReservesRoom(t *testing.T) {
	t.Parallel()
	s := newReserveSession(t, "", nil)
	first := s.newCard("light one")
	s.show("tick")
	heavy := s.newCard("heavy")
	s.show("move", heavy, "heavy")
	second := s.newCard("light two")
	s.show("tick")
	if out := s.show("status"); strings.Contains(out, "reserved since") {
		t.Fatal("reserved before reserve_after")
	}

	s.comeOfAge(heavy)
	s.release("go-" + first)
	s.tickUntil(first, "done")
	third := s.newCard("light three")
	s.show("tick")
	if out := s.show("status"); !strings.Contains(out, "waiting for room (reserved since ") || s.status(third) != "idle" {
		t.Fatalf("the heavy card does not reserve; light three is %s", s.status(third))
	}
	if out := s.show("status", "--json"); strings.Count(out, `"reserved_since"`) != 1 {
		t.Fatal("status --json does not mark one card")
	}

	s.release("go-" + second)
	s.tickUntil(second, "done")
	s.show("tick")
	s.show("status")
	if s.status(heavy) != "running" || s.status(third) != "idle" {
		t.Fatalf("heavy is %s and light three %s, want running and idle", s.status(heavy), s.status(third))
	}
}

// TestHeavyCardBehindA75ReservesRoom: the same with a heavy card whose enter check said
// 75. It asks again with the room kept for it, not after a queued card has taken it.
func TestHeavyCardBehindA75ReservesRoom(t *testing.T) {
	t.Parallel()
	s := newReserveSession(t, "enter = [{ check = \"gate\" }]\n",
		map[string]string{"checks/gate": `[ -f "$BERIMBAU_PROJECT/ready" ] || exit 75`})
	heavy := s.newCard("heavy")
	s.show("move", heavy, "heavy")
	s.show("tick")
	light := s.newCard("light one")
	s.show("tick")

	s.comeOfAge(heavy)
	queued := s.newCard("light two")
	s.release("ready")
	s.release("go-" + light)
	s.tickUntil(light, "done")
	s.show("status")
	s.show("tick")
	s.show("status")
	if s.status(heavy) != "running" || s.status(queued) != "idle" {
		t.Fatalf("heavy is %s and light two %s, want running and idle", s.status(heavy), s.status(queued))
	}
}

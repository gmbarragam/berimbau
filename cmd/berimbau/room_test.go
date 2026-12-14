package main_test

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/ids"
)

// On the board init writes, with wip 1, the slot a newer card frees mid-tick goes to
// the oldest card waiting, not to the next by id.
func TestWatchGivesAFreedSlotToTheOldestCard(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("needs git: %v", err)
	}
	root := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	write(t, cfg, config+"wip = 1\n")
	c := &cli{t: t, bin: build(t), dir: root, configPath: cfg}
	git := func(script string) {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", script)
		cmd.Dir = root
		cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %v\n%s", err, out)
		}
	}
	show := func(args ...string) string {
		t.Helper()
		out, errOut, code := c.run(args...)
		if code != 0 {
			t.Fatalf("berimbau %v: exit %d\n%s%s", args, code, out, errOut)
		}
		t.Logf("$ berimbau %s\n%s", strings.Join(args, " "), out)
		return out
	}

	git("git init -q -b main")
	show("init", "--runner", "none")
	var cards []string
	gate := func(id string) { write(t, filepath.Join(root, "go-"+id), "") }
	t.Cleanup(func() {
		for _, id := range cards {
			gate(id)
		}
	})
	for _, agent := range []string{"planner", "builder"} {
		write(t, filepath.Join(root, ".berimbau", "agents", agent),
			"#!/bin/sh\necho \"$BERIMBAU_CARD_ID\" >> \"$BERIMBAU_PROJECT/started\"\n"+
				"while [ ! -f \"$BERIMBAU_PROJECT/go-$BERIMBAU_CARD_ID\" ]; do sleep 0.05; done\n")
	}
	git("git add .berimbau .gitignore && git commit -qm board")
	show("update", "--yes")
	newCard := func(args ...string) string {
		// The room goes by card id, and the wall clock can step back between two cards
		// (WSL2 resyncs it), so wait until it is past the last one's.
		if len(cards) > 0 {
			last, err := ids.Time(cards[len(cards)-1])
			if err != nil {
				t.Fatal(err)
			}
			for time.Now().UnixMilli() <= last.UnixMilli() {
				time.Sleep(time.Millisecond)
			}
		}
		id := strings.Fields(show(append([]string{"add"}, args...)...))[0]
		cards = append(cards, id)
		return id
	}

	a := newCard("A", "--no-take")
	b := newCard("B")
	show("tick")
	third := newCard("C")
	show("take", a)
	gate(b)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		exits, err := filepath.Glob(filepath.Join(root, ".berimbau", "runs", b, "*", "exit.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(exits) == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("B's run never ended")
		}
	}

	// A's and C's agents are held until the watch's first tick is over, so its output
	// shows which of the two got the room. That tick ends by moving B to build,
	// where B finds no room.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	watch := exec.CommandContext(ctx, c.bin, "tick", "--watch", "--interval", "1s")
	watch.Dir = c.dir
	watch.Env = []string{"PATH=/usr/bin:/bin:" + filepath.Dir(c.bin), "HOME=" + t.TempDir(), "BERIMBAU_CONFIG=" + c.configPath}
	out, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	watch.Stderr = os.Stderr
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	released := false
	for lines := bufio.NewScanner(out); lines.Scan(); {
		t.Log(lines.Text())
		if !released && strings.HasSuffix(lines.Text(), "enter step build") {
			released = true
			gate(a)
			gate(third)
		}
	}
	if err := watch.Wait(); err != nil || !released {
		t.Fatalf("tick --watch: released %v, %v", released, err)
	}
	show("status")
	// One line per agent run, as they started.
	data, err := os.ReadFile(filepath.Join(root, "started"))
	if err != nil {
		t.Fatal(err)
	}
	names := strings.NewReplacer(a, "A", b, "B", third, "C")
	got := strings.Join(strings.Fields(names.Replace(string(data))), " ")
	if want := "B A A B C C"; got != want {
		t.Fatalf("agents started in the order %q, want %q", got, want)
	}
}

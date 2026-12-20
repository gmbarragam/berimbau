package engine_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const (
	mdBoard = "runner = \"r\"\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }]\n"
	mdSteps = mdBoard + "[[step]]\nid = \"other\"\nagents = [{ name = \"b\" }]\n"
)

// asker is a runner that logs each can-run and exits with the code in $OUT/code-<agent>,
// 0 without one. As an agent it waits while $OUT/block exists.
const asker = `case "$1" in
can-run)
	n=$(basename "$3" .md)
	echo "$1 $2 $n HOME=$HOME FOO=$FOO" >> "$OUT/asked"
	[ -f "$OUT/sleep" ] && sleep 30
	[ -f "$OUT/code-$n" ] || exit 0
	echo "no tool for $n"
	exit $(cat "$OUT/code-$n") ;;
*) while [ -f "$OUT/block" ]; do sleep 0.05; done ;;
esac`

// canRunBench is an auto_take bench whose .md agents a and b are run by asker, marked or
// not, with a clock the test moves.
func canRunBench(t *testing.T, board string, marked bool) (*bench, *time.Duration) {
	t.Helper()
	marker := ""
	if marked {
		marker = "# berimbau-runner: can-run\n"
	}
	b := newBench(t, board, map[string]string{"runners/r": marker + asker, "agents/a.md": "work", "agents/b.md": "other work"})
	b.deps.Config.AutoTake = true
	base, offset := time.Now(), new(time.Duration)
	b.deps.CanRun = engine.NewCanRun(func() time.Time { return base.Add(*offset) })
	return b, offset
}

func (b *bench) answer(agent, code string) {
	write(b.t, filepath.Join(b.out, "code-"+agent), code)
}

// asked is one line per can-run the runner got.
func (b *bench) asked() []string {
	raw, _ := os.ReadFile(filepath.Join(b.out, "asked"))
	return slices.Collect(strings.Lines(string(raw)))
}

func (b *bench) free(card string) {
	b.t.Helper()
	if v := b.view(card); len(v.Records) != 1 || v.AutoTakeable || v.Hold == nil || v.Hold.Reason != engine.HoldCannotRun {
		b.t.Fatalf("card %s: events %v, auto takeable %v, hold %+v; want free and cannot_run", card, kinds(v), v.AutoTakeable, v.Hold)
	}
}

func (b *bench) wasTaken(card string) {
	b.t.Helper()
	if v := b.view(card); !slices.Contains(kinds(v), event.Taken) {
		b.t.Fatalf("card %s was not taken: %v, hold %+v", card, kinds(v), v.Hold)
	}
}

func TestAutoTakeLeavesCardThatCannotRun(t *testing.T) {
	t.Parallel()
	b, _ := canRunBench(t, mdSteps, true)
	b.answer("a", "75")
	left, moved := b.untaken(), b.untaken()
	if _, err := b.engine().Move(ctx, moved.ID, "other", "test"); err != nil {
		t.Fatal(err)
	}
	res := b.tick()
	b.wasTaken(moved.ID)
	b.free(left.ID)
	if h := b.view(left.ID).Hold; h.Detail != "a: no tool for a" {
		t.Errorf("detail %q", h.Detail)
	}
	i := slices.IndexFunc(res.Cards, func(c engine.CardTick) bool { return c.Card == left.ID })
	if i < 0 || res.Cards[i].Hold == nil || res.Cards[i].Hold.Reason != engine.HoldCannotRun {
		t.Errorf("tick = %+v, want the cannot_run hold", res)
	}
	if got := b.inbox(b.deps)[left.ID]; !slices.Equal(got, []string{"blocked"}) {
		t.Errorf("inbox %v, want blocked", got)
	}
}

func TestRunnerWithoutMarkerIsNeverAsked(t *testing.T) {
	t.Parallel()
	b, _ := canRunBench(t, mdBoard, false)
	b.answer("a", "75")
	c := b.untaken()
	b.tick()
	b.wasTaken(c.ID)
	if got := b.asked(); len(got) != 0 {
		t.Errorf("asked %q", got)
	}
}

func TestCanRunOtherExitTakes(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"1", "2", "timeout"} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			b, _ := canRunBench(t, mdBoard, true)
			if code == "timeout" {
				engine.SetCanRunTimeout(b.deps.CanRun, 200*time.Millisecond)
				write(t, filepath.Join(b.out, "sleep"), "")
			} else {
				b.answer("a", code)
			}
			c := b.untaken()
			res := b.tick()
			b.wasTaken(c.ID)
			if len(res.Cards) != 1 || !strings.Contains(strings.Join(res.Cards[0].Warnings, "\n"), "no answer about agent a") {
				t.Errorf("tick = %+v, want a warning", res)
			}
		})
	}
}

func TestCanRunAllEntries(t *testing.T) {
	t.Parallel()
	const board = "runner = \"r\"\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\" }, { name = \"b\" }]\n"
	b, offset := canRunBench(t, board, true)
	b.answer("a", "75")
	b.answer("b", "75")
	c := b.untaken()
	b.tick()
	b.free(c.ID)
	if h := b.view(c.ID).Hold; h.Detail != "a: no tool for a; b: no tool for b" {
		t.Errorf("detail %q", h.Detail)
	}
	b.answer("b", "0")
	*offset += 5 * time.Minute
	b.tick()
	b.wasTaken(c.ID)
}

func TestCanRunNothingToAsk(t *testing.T) {
	t.Parallel()
	for name, board := range map[string]string{
		"no agents":  "runner = \"r\"\n[[step]]\nid = \"work\"\ngate = \"human\"\n",
		"executable": "runner = \"r\"\n[[step]]\nid = \"work\"\nagents = [{ name = \"once\" }]\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, board, map[string]string{"runners/r": "# berimbau-runner: can-run\n" + asker, "agents/once": "exit 0"})
			b.deps.Config.AutoTake = true
			c := b.untaken()
			b.tick()
			b.wasTaken(c.ID)
			if got := b.asked(); len(got) != 0 {
				t.Errorf("asked %q", got)
			}
		})
	}
}

func TestCanRunAnswerKept(t *testing.T) {
	t.Parallel()
	b, offset := canRunBench(t, mdBoard, true)
	b.answer("a", "75")
	var cards []string
	for range 20 {
		cards = append(cards, b.untaken().ID)
	}
	starts := func(want int, when string) {
		t.Helper()
		b.tick()
		b.tick()
		if got := len(b.asked()); got != want {
			t.Fatalf("%s: %d starts, want %d", when, got, want)
		}
	}
	starts(1, "20 free cards")
	*offset += 5*time.Minute - time.Second
	starts(1, "within 5 minutes")
	*offset += time.Second
	starts(2, "after 5 minutes")
	write(t, filepath.Join(b.root, ".berimbau", "agents", "a.md"), "edited work")
	b.activate(b.deps)
	starts(3, "an edited md")
	b.answer("a", "0")
	starts(3, "a tool installed, within 5 minutes")
	*offset += 5 * time.Minute
	b.tick()
	b.wasTaken(cards[0])
}

func TestTakeRefusesCardThatCannotRun(t *testing.T) {
	t.Parallel()
	for name, auto := range map[string]bool{"auto_take on": true, "auto_take off": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, _ := canRunBench(t, mdBoard, true)
			b.deps.Config.AutoTake = auto
			b.answer("a", "75")
			c := b.untaken()
			if !auto {
				b.tick()
				b.view(c.ID)
				b.inbox(b.deps)
				if got := b.asked(); len(got) != 0 {
					t.Fatalf("auto_take off asked %q", got)
				}
			}
			for range 2 { // take asks afresh every time
				_, err := b.engine().Take(ctx, c.ID)
				if err == nil || !strings.Contains(err.Error(), c.ID) || !strings.Contains(err.Error(), "a: no tool for a") {
					t.Fatalf("take = %v", err)
				}
			}
			if n := len(b.view(c.ID).Records); n != 1 {
				t.Errorf("%d events, want 1", n)
			}
			b.answer("a", "0")
			b.take(c.ID)
		})
	}
}

func TestTakenCardNotAsked(t *testing.T) {
	t.Parallel()
	b, offset := canRunBench(t, mdBoard, true)
	b.deps.Config.InlineWait = 0
	write(t, filepath.Join(b.out, "block"), "")
	c := b.newCard("")
	b.answer("a", "75")
	quiet := func(when string) {
		t.Helper()
		*offset += time.Hour
		b.take(c.ID)
		b.view(c.ID)
		if got := b.asked(); len(got) != 1 {
			t.Fatalf("%s: asked %q", when, got)
		}
	}
	quiet("taken")
	b.tick()
	if s := b.view(c.ID).Card.Status; s != state.Running {
		t.Fatalf("status %s, want running", s)
	}
	quiet("running")
	if _, err := b.engine().Stop(ctx, c.ID, "enough"); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(b.out, "block"))
	b.tick()
	b.until(c.ID, "stopped", is(state.Stopped))
	quiet("stopped")
}

func TestCanRunEnv(t *testing.T) {
	t.Setenv("FOO", "bar")
	const board = "runner = \"r\"\n[[step]]\nid = \"work\"\nagents = [{ name = \"a\", isolated_home = true }]\n"
	b, _ := canRunBench(t, board, true)
	b.deps.Config.Env["agent:a"] = []string{"FOO"}
	b.answer("a", "75")
	b.untaken()
	b.tick()
	placeholder := filepath.Join(b.root, ".berimbau", "runs", "can-run")
	want := "can-run agent a HOME=" + filepath.Join(placeholder, "home") + " FOO=bar\n"
	if got := b.asked(); len(got) != 1 || got[0] != want {
		t.Errorf("asked %q, want %q", got, want)
	}
	if _, err := os.Stat(placeholder); !os.IsNotExist(err) {
		t.Errorf("the placeholder run directory: %v", err)
	}
}

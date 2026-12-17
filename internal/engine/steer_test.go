package engine_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/state"
)

const (
	steerHeader = "A person sent these messages about this card:\n"
	steerBoard  = "[[step]]\nid = \"fix\"\nagents = [{ name = \"work\" }]\n"
	// waitGo keeps an agent running until the test writes OUT/go.
	waitGo = `while [ ! -f "$OUT/go" ]; do sleep 0.02; done
`
	// deliver waits for a message and marks it delivered, as a runner does.
	deliver = `echo "$BERIMBAU_STEER" > "$OUT/dir"
while ! ls "$BERIMBAU_STEER"/*.txt >/dev/null 2>&1; do sleep 0.02; done
mkdir -p "$BERIMBAU_STEER/delivered" && mv "$BERIMBAU_STEER"/*.txt "$BERIMBAU_STEER/delivered/"
`
)

func (b *bench) steer(ref, text string) engine.SteerResult {
	b.t.Helper()
	res, err := b.engine().Steer(ctx, ref, text)
	if err != nil {
		b.t.Fatal(err)
	}
	return res
}

func (b *bench) goOn() { write(b.t, filepath.Join(b.out, "go"), "") }

func steerFiles(t *testing.T, b *bench, card, run string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(b.root, ".berimbau", "*", card, run, "steer", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSteerRunningCardWritesEventAndFile(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": `ls "$BERIMBAU_STEER" > /dev/null || exit 1
` + waitGo})
	id := b.newCard("").ID
	run := b.until(id, "running", agentRunning).Active.ID

	res := b.steer(id, "go left")
	if res.Run != run || res.When != "" {
		t.Fatalf("result run %q when %q, want run %q", res.Run, res.When, run)
	}
	v := b.view(id)
	last := v.Records[len(v.Records)-1]
	if last.Kind != event.Steered || last.Run == nil || *last.Run != run || last.Step != "fix" ||
		last.Text["message"] != "go left" || !strings.Contains(string(last.Data), run) {
		t.Fatalf("last event %+v", last.Event)
	}
	files := steerFiles(t, b, id, run)
	if len(files) != 1 || filepath.Base(files[0]) != last.ID+".txt" {
		t.Fatalf("steer files %v", files)
	}
	if got, _ := os.ReadFile(files[0]); string(got) != "go left" {
		t.Fatalf("file holds %q", got)
	}
	b.tick()
	if c := b.view(id).Card; !agentRunning(c) || c.Active.ID != run {
		t.Fatalf("the run did not stay active: %+v", c)
	}
	b.goOn()
	b.until(id, "done", is(state.Done))
	if got := outcomes(t, b.view(id)); strings.Join(got, ",") != "done" {
		t.Fatalf("outcomes %v", got)
	}
}

func TestSteerIdleCardReachesNextFeedback(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"max_attempts = 4\nexit = [{ check = \"review\" }]\n", map[string]string{
		"agents/work":   counted + keepFeedback + `[ $n != 2 ] || exec sleep 30`,
		"checks/review": `[ -f "$OUT/reviewed" ] || { touch "$OUT/reviewed"; echo "fix X"; exit 1; }`,
	})
	id := b.newCard("").ID
	if res := b.steer(id, "before any run"); res.Run != "" {
		t.Fatalf("an idle card has no run: %+v", res)
	}
	b.until(id, "the second run", func(c state.Card) bool { return agentRunning(c) && c.Launches == 2 })
	if got, want := b.read("feedback1"), steerHeader+"\nbefore any run\n"; got != want {
		t.Fatalf("first feedback %q, want %q", got, want)
	}
	b.steer(id, "second message")
	b.until(id, "done", is(state.Done))
	want := "fix X\n\n" + steerHeader + "\nsecond message\n\n" + note(endedRuns(b, id)[1], "3s")
	if got := b.read("feedback3"); got != want {
		t.Fatalf("third feedback %q, want %q", got, want)
	}
}

func TestUndeliveredSteerReachesNextRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"max_attempts = 4\n", map[string]string{
		"agents/work": counted + keepFeedback + `[ $n != 1 ] || exec sleep 30
[ $n != 2 ] || exit 1`,
	})
	id := b.newCard("").ID
	b.until(id, "running", agentRunning)
	b.steer(id, "remember me")
	c := b.until(id, "done", is(state.Done))
	for _, f := range []string{"feedback2", "feedback3"} {
		if got := b.read(f); !strings.Contains(got, "remember me") {
			t.Errorf("%s = %q", f, got)
		}
	}
	if len(c.Steers) != 0 {
		t.Errorf("still pending after an answer: %+v", c.Steers)
	}
}

// A runner keeps the last 64 KiB of the feedback: a run is given only what fits.
func TestSteersPastTheFeedbackBoundWait(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{"agents/work": counted + keepFeedback})
	id := b.newCard("").ID
	for i := range 6 {
		m := fmt.Sprintf("message %d ", i)
		b.steer(id, m+strings.Repeat("x", engine.MaxSteer-len(m)))
	}
	c := b.until(id, "done", is(state.Done))
	got := b.read("feedback1")
	if len(got) > 48<<10 || !strings.Contains(got, "message 3 ") || strings.Contains(got, "message 4 ") {
		t.Errorf("feedback of %d bytes", len(got))
	}
	if len(c.Steers) != 2 {
		t.Errorf("pending %d messages, want the 2 that were not given", len(c.Steers))
	}
}

func TestUnreadFeedbackSteerStaysPending(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{
		"agents/work": `printf '{"feedback_unread":true}' > "$BERIMBAU_RUN_DIR/meta.json"; exit 76`,
	})
	id := b.newCard("").ID
	b.steer(id, "still unread")
	c := b.until(id, "parked", func(c state.Card) bool { return c.Launches == 1 && c.Active == nil })
	if len(c.Steers) != 1 {
		t.Fatalf("pending %+v", c.Steers)
	}
}

func TestDeliveredSteerIsNotRepeated(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{
		"agents/work": counted + keepFeedback + `[ $n != 1 ] || {
` + deliver + `exit 1; }`,
	})
	id := b.newCard("").ID
	b.until(id, "running", agentRunning)
	b.steer(id, "once only")
	c := b.until(id, "done", is(state.Done))
	if got := b.read("feedback2"); strings.Contains(got, "once only") || len(c.Steers) != 0 {
		t.Fatalf("repeated: feedback %q, pending %+v", got, c.Steers)
	}
}

func TestSteerDeliveredAfterCrash(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard, map[string]string{
		"agents/work": counted + `[ $n != 1 ] || {
` + deliver + `exit 1; }`,
	})
	id := b.newCard("").ID
	b.until(id, "running", agentRunning)
	b.steer(id, "once only")
	crashed := false
	b.hook = func(point string) {
		if point == "before run_ended" && !crashed {
			crashed = true
			panic("crash")
		}
	}
	for !crashed {
		func() {
			defer func() { _ = recover() }()
			b.engine().Tick(ctx)
		}()
	}
	c := b.until(id, "done", is(state.Done))
	var delivered int
	for _, r := range b.view(id).Records {
		if r.Kind == event.RunEnded {
			delivered += strings.Count(string(r.Data), "steer_delivered")
		}
	}
	if delivered != 1 || len(c.Steers) != 0 {
		t.Fatalf("delivery recorded %d times, pending %+v", delivered, c.Steers)
	}
}

func TestSteerOtherCheckoutRunWritesNoFile(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": waitGo})
	other := b.checkout()
	id := b.newCard("").ID
	run := b.until(id, "running", agentRunning).Active.ID
	res, err := engine.Open(other).Steer(ctx, id, "hello")
	if err != nil || res.Run != "" {
		t.Fatalf("result %+v, %v", res, err)
	}
	if files := steerFiles(t, b, id, run); len(files) != 0 {
		t.Fatalf("files %v", files)
	}
	if _, err := engine.Open(other).Steer(ctx, "", "hello"); err == nil {
		t.Fatal("picked a card whose run is in another checkout")
	}
	b.goOn()
	b.until(id, "done", is(state.Done))
}

func TestSteerPicksTheOnlyRunningCard(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": waitGo})
	b.deps.Config.WIP = 2
	first := b.newCard("").ID
	if _, err := b.engine().Steer(ctx, "", "x"); err == nil {
		t.Fatal("no run: want an error")
	}
	b.until(first, "running", agentRunning)
	if res := b.steer("", "x"); res.Card.ID != first {
		t.Fatalf("picked %s", res.Card.ID)
	}
	second := b.newCard("").ID
	b.until(second, "running", agentRunning)
	if _, err := b.engine().Steer(ctx, "", "x"); err == nil || !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) {
		t.Fatalf("two runs: %v", err)
	}
	b.goOn()
	b.until(first, "done", is(state.Done))
	b.until(second, "done", is(state.Done))
}

func TestSteerRefuses(t *testing.T) {
	t.Parallel()
	b := newBench(t, steerBoard, map[string]string{"agents/work": `true`})
	open := b.newCard("").ID
	cancelled := b.newCard("").ID
	if _, err := b.engine().Cancel(ctx, cancelled, ""); err != nil {
		t.Fatal(err)
	}
	refused := func(ref, text, why string) {
		t.Helper()
		if _, err := b.engine().Steer(ctx, ref, text); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("steer %q: error %v, want %q", ref, err, why)
		}
	}
	refused(open, " \n ", "empty")
	refused(open, strings.Repeat("a", engine.MaxSteer+1), "the most is")
	refused("nope", "x", "nope")
	refused(cancelled, "x", "cancelled")
	b.steer(open, strings.Repeat("a", engine.MaxSteer))
	b.until(open, "done", is(state.Done))
	refused(open, "x", "done")
	if n := len(slices.DeleteFunc(kinds(b.view(open)), func(k event.Kind) bool { return k != event.Steered })); n != 1 {
		t.Errorf("%d steered events, want only the accepted one", n)
	}
}

func TestSteerReportsProgressWhen(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ progress, want string }{
		"after_turn":   {`{"steer":"after_turn"}`, "after_turn"},
		"absent":       {`{"line":"x"}`, ""},
		"not a string": {`{"steer":7}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, steerBoard, map[string]string{"agents/work": `echo '` + tc.progress + `' > "$BERIMBAU_RUN_DIR/progress.json"
touch "$OUT/wrote"
` + waitGo})
			id := b.newCard("").ID
			b.until(id, "wrote", func(c state.Card) bool {
				_, err := os.Stat(filepath.Join(b.out, "wrote"))
				return err == nil && agentRunning(c)
			})
			if res := b.steer(id, "x"); res.Run == "" || res.When != tc.want {
				t.Errorf("run %q when %q, want %q", res.Run, res.When, tc.want)
			}
			b.goOn()
			b.until(id, "done", is(state.Done))
		})
	}
}

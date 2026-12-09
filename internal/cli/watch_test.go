package cli

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// script is a pass and a poll that return the given results one by one, then fail the
// test. calls records the order of the passes, polls and sleeps.
type script struct {
	t      *testing.T
	passes []tickPass
	outs   []string
	polls  []tickPass
	n, m   int
	calls  []string
}

func (s *script) pass() (string, tickPass) {
	s.t.Helper()
	if s.n >= len(s.passes) {
		s.t.Fatalf("pass %d: the watch should have stopped", s.n+1)
	}
	s.n++
	s.calls = append(s.calls, "pass")
	return s.outs[s.n-1], s.passes[s.n-1]
}

func (s *script) poll() tickPass {
	s.t.Helper()
	if s.m >= len(s.polls) {
		s.t.Fatalf("poll %d: not expected", s.m+1)
	}
	s.m++
	s.calls = append(s.calls, "poll")
	return s.polls[s.m-1]
}

// watchRun runs the loop with a sleeper that records its pauses and calls after(n) on
// the nth one.
func watchRun(t *testing.T, forever bool, s *script, after func(n int, cancel context.CancelFunc)) (code int, stdout, stderr string, pauses []time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb bytes.Buffer
	sleeper := func(_ context.Context, d time.Duration) {
		pauses = append(pauses, d)
		s.calls = append(s.calls, "sleep")
		if after != nil {
			after(len(pauses), cancel)
		}
	}
	code = watchLoop(ctx, 7*time.Second, forever, s.pass, s.poll, sleeper, &out, &errb)
	return code, out.String(), errb.String(), pauses
}

// watchLoop is the watch's loop on scripted passes and polls, as watch builds it.
func watchLoop(ctx context.Context, interval time.Duration, forever bool,
	pass func() (string, tickPass), poll func() tickPass, sleep func(context.Context, time.Duration),
	stdout, stderr io.Writer) int {
	return runLoop(ctx, interval, watchPass(ctx, interval, forever, pass, poll, stdout, stderr), sleep,
		func() int { return stoppedBySignal(stderr) })
}

func TestRunLoopEndsWhenPassIsDone(t *testing.T) {
	passes, sleeps := 0, 0
	pass := func() (int, bool) { passes++; return 3, passes == 2 }
	code := runLoop(context.Background(), time.Second, pass,
		func(context.Context, time.Duration) { sleeps++ }, func() int { t.Error("onStop"); return 9 })
	if code != 3 || passes != 2 || sleeps != 1 {
		t.Errorf("code %d, %d passes, %d sleeps; want 3, 2, 1", code, passes, sleeps)
	}
}

func TestRunLoopStopsOnContextAfterSleep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	passes := 0
	pass := func() (int, bool) { passes++; return 0, false }
	code := runLoop(ctx, time.Second, pass, func(context.Context, time.Duration) { cancel() }, func() int { return 7 })
	if code != 7 || passes != 1 {
		t.Errorf("code %d after %d passes; want onStop's 7 after 1", code, passes)
	}
}

func TestIntervalFlag(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration
		err  bool
	}{
		{nil, 15 * time.Second, false},
		{[]string{"--interval", "1s"}, time.Second, false},
		{[]string{"--interval", "999ms"}, 0, true},
		{[]string{"--interval", "0s"}, 0, true},
	} {
		a, err := parse("serve", command{max: 0, flags: "interval"}, tc.args)
		if err == nil {
			err = intervalFlag(&a)
		}
		switch {
		case tc.err && (err == nil || !strings.Contains(err.Error(), "under the minimum of 1s")):
			t.Errorf("%v: err %v, want the minimum error", tc.args, err)
		case !tc.err && (err != nil || a.interval != tc.want):
			t.Errorf("%v: interval %v, err %v; want %v", tc.args, a.interval, err, tc.want)
		}
	}
	for _, args := range [][]string{{"serve", "--interval", "500ms"}, {"tick", "--watch", "--interval", "500ms"}} {
		var out, errb bytes.Buffer
		code := Main(args, strings.NewReader(""), &out, &errb, nil)
		if code != exitInvalid || !strings.Contains(errb.String(), "--interval 500ms is under the minimum of 1s") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errb.String())
		}
	}
}

func live() tickPass { return tickPass{live: true} }

// cancelAt is a signal that arrives during the nth pause.
func cancelAt(nth int) func(int, context.CancelFunc) {
	return func(n int, cancel context.CancelFunc) {
		if n == nth {
			cancel()
		}
	}
}

const (
	idleLine   = "berimbau tick: idle: nothing taken here waits on the engine; polling every 7s (Ctrl-C stops)\n"
	resumeLine = "berimbau tick: resuming: a card taken here waits on the engine again\n"
)

func wantLines(t *testing.T, errOut string, idle, resume int) {
	t.Helper()
	if i, r := strings.Count(errOut, idleLine), strings.Count(errOut, resumeLine); i != idle || r != resume {
		t.Errorf("%d idle and %d resume lines, want %d and %d:\n%s", i, r, idle, resume, errOut)
	}
}

func TestWatchPrintsOnlyWhatChanged(t *testing.T) {
	s := &script{t: t,
		outs:   []string{"A\n", "A\n", "", "A\n", "B\n", ""},
		passes: []tickPass{live(), live(), {live: true, quiet: true}, live(), live(), {quiet: true}}}
	code, out, errOut, pauses := watchRun(t, false, s, nil)
	if code != 0 || out != "A\nA\nB\n" {
		t.Errorf("exit %d, stdout %q; want 0 and each change once", code, out)
	}
	if want := slices.Repeat([]time.Duration{7 * time.Second}, 5); !slices.Equal(pauses, want) {
		t.Errorf("pauses %v, want 5 of the interval", pauses)
	}
	if !strings.Contains(errOut, "nothing taken here waits on the engine") || !strings.Contains(errOut, "--forever") {
		t.Errorf("stderr %q does not say why it stopped and how to stay", errOut)
	}
	if s.m != 0 {
		t.Errorf("polled %d times without --forever", s.m)
	}
}

func TestWatchStopsWhenNothingWaitsOnTheEngine(t *testing.T) {
	s := &script{t: t, outs: []string{"x  park: awaiting_human (gate)\n"}, passes: []tickPass{{}}}
	code, out, _, pauses := watchRun(t, false, s, nil)
	if code != 0 || out != "x  park: awaiting_human (gate)\n" || len(pauses) != 0 {
		t.Errorf("exit %d, stdout %q, %d pauses; want the last output, exit 0, no sleep", code, out, len(pauses))
	}
	if s.m != 0 {
		t.Errorf("polled %d times without --forever", s.m)
	}
}

func TestWatchForeverOnlyStopsOnASignal(t *testing.T) {
	s := &script{t: t, outs: []string{"", "", ""}, passes: []tickPass{live(), live(), {seen: "a"}},
		polls: []tickPass{{seen: "a"}}}
	code, _, errOut, pauses := watchRun(t, true, s, cancelAt(4))
	if code != 0 || len(pauses) != 4 || s.n != 3 || s.m != 1 || !strings.Contains(errOut, "stopped") {
		t.Errorf("exit %d after %d passes, %d polls and %d pauses, stderr %q; want 0 after 3, 1 and 4",
			code, s.n, s.m, len(pauses), errOut)
	}
}

func TestWatchForeverIdlesOnPollsOnly(t *testing.T) {
	s := &script{t: t, outs: []string{""}, passes: []tickPass{{seen: "a"}},
		polls: []tickPass{{seen: "a"}, {seen: "a"}, {seen: "a"}}}
	code, _, errOut, _ := watchRun(t, true, s, cancelAt(4))
	if code != 0 || s.n != 1 || s.m != 3 {
		t.Errorf("exit %d after %d passes and %d polls, want 0, 1 and 3", code, s.n, s.m)
	}
	wantLines(t, errOut, 1, 0)
}

func TestWatchForeverResumesWhenThePollIsLive(t *testing.T) {
	s := &script{t: t, outs: []string{"X\n", "X\n", ""}, passes: []tickPass{{seen: "a"}, {live: true, seen: "b"}, {seen: "c"}},
		polls: []tickPass{{live: true, seen: "b"}}}
	code, out, errOut, _ := watchRun(t, true, s, cancelAt(3))
	if code != 0 || out != "X\nX\n" {
		t.Errorf("exit %d, stdout %q; want 0 and X again after the resume", code, out)
	}
	if want := []string{"pass", "sleep", "poll", "pass", "sleep", "pass", "sleep"}; !slices.Equal(s.calls, want) {
		t.Errorf("calls %v, want %v", s.calls, want)
	}
	wantLines(t, errOut, 2, 1)
}

func TestWatchForeverTicksOnceOnAChangeThatLeavesNothingToDo(t *testing.T) {
	s := &script{t: t, outs: []string{"", "released\n"}, passes: []tickPass{{seen: "a"}, {seen: "b"}},
		polls: []tickPass{{seen: "b"}, {seen: "b"}}}
	code, out, errOut, _ := watchRun(t, true, s, cancelAt(3))
	if code != 0 || out != "released\n" || s.n != 2 || s.m != 2 {
		t.Errorf("exit %d, stdout %q after %d passes and %d polls; want 0, 2 and 2", code, out, s.n, s.m)
	}
	wantLines(t, errOut, 1, 0)
}

func TestWatchForeverRetriesAfterABusyTick(t *testing.T) {
	s := &script{t: t, outs: []string{"", ""}, passes: []tickPass{{}, {seen: "a"}}, polls: []tickPass{{seen: "a"}}}
	if code, _, _, _ := watchRun(t, true, s, cancelAt(2)); code != 0 || s.n != 2 {
		t.Errorf("exit %d after %d passes, want another pass after the busy one", code, s.n)
	}
}

func TestWatchForeverStopsWithTheCodeOfAFailedPoll(t *testing.T) {
	for _, code := range []int{exitInvalid, exitUnavailable} {
		s := &script{t: t, outs: []string{""}, passes: []tickPass{{seen: "a"}}, polls: []tickPass{{code: code}}}
		got, _, _, pauses := watchRun(t, true, s, nil)
		if got != code || s.n != 1 || len(pauses) != 1 {
			t.Errorf("poll exit %d: watch exit %d, %d passes, %d pauses", code, got, s.n, len(pauses))
		}
	}
}

func TestWatchForeverSignalDuringAPoll(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var out, errb bytes.Buffer
	passes := 0
	pass := func() (string, tickPass) {
		passes++
		return "", tickPass{seen: "a"}
	}
	poll := func() tickPass {
		cancel() // the signal arrives during the poll
		return tickPass{live: true, seen: "b"}
	}
	code := watchLoop(ctx, 7*time.Second, true, pass, poll, func(context.Context, time.Duration) {}, &out, &errb)
	if code != 0 || passes != 1 || !strings.Contains(errb.String(), "stopped") {
		t.Errorf("exit %d after %d passes, stderr %q; want 0, 1 pass, stopped", code, passes, errb.String())
	}
	wantLines(t, errb.String(), 1, 0)
}

func TestWatchSignalEndsAfterThePassThatIsRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var out, errb bytes.Buffer
	passes := 0
	pass := func() (string, tickPass) {
		passes++
		cancel() // the signal arrives during the tick
		return "launch builder\n", live()
	}
	sleeper := func(context.Context, time.Duration) { t.Error("slept after a signal") }
	poll := func() tickPass { t.Error("polled without --forever"); return tickPass{} }
	if code := watchLoop(ctx, time.Second, false, pass, poll, sleeper, &out, &errb); code != 0 || passes != 1 || out.String() != "launch builder\n" {
		t.Errorf("exit %d after %d passes, stdout %q; want the running pass finished, printed, exit 0", code, passes, out.String())
	}
}

func TestWatchStopsWithTheCodeOfAFailedTick(t *testing.T) {
	for _, code := range []int{exitInvalid, exitUnavailable} {
		s := &script{t: t, outs: []string{"x  launch\n"}, passes: []tickPass{{code: code, live: true}}}
		got, out, _, pauses := watchRun(t, true, s, nil)
		if got != code || out != "x  launch\n" || len(pauses) != 0 {
			t.Errorf("tick exit %d: watch exit %d, stdout %q, %d pauses", code, got, out, len(pauses))
		}
	}
}

func TestWatchFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want time.Duration
		err  string
	}{
		{[]string{"--watch"}, 15 * time.Second, ""},
		{[]string{"--watch", "--interval", "1s"}, time.Second, ""},
		{[]string{"--watch", "--interval=2m", "--forever"}, 2 * time.Minute, ""},
		{[]string{"--watch", "--interval", "999ms"}, 0, "minimum of 1s"},
		{[]string{"--watch", "--interval", "0s"}, 0, "minimum of 1s"},
		{[]string{"--watch", "--interval", "-5s"}, 0, "minimum of 1s"},
		{[]string{"--watch", "--interval", "soon"}, 0, "invalid"},
		{[]string{"--interval", "5s"}, 0, "only go with --watch"},
		{[]string{"--forever"}, 0, "only go with --watch"},
	} {
		a, err := parse("tick", command{max: 0, flags: "watch interval forever"}, tc.args)
		if err == nil {
			err = a.watchFlags()
		}
		switch {
		case tc.err == "" && (err != nil || a.interval != tc.want):
			t.Errorf("%v: interval %v, err %v; want %v", tc.args, a.interval, err, tc.want)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%v: err %v; want one with %q", tc.args, err, tc.err)
		}
	}
}

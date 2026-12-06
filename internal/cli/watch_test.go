package cli

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// script is a pass that returns the given passes one by one, then fails the test.
type script struct {
	t      *testing.T
	passes []tickPass
	outs   []string
	n      int
}

func (s *script) pass() (string, tickPass) {
	s.t.Helper()
	if s.n >= len(s.passes) {
		s.t.Fatalf("pass %d: the watch should have stopped", s.n+1)
	}
	s.n++
	return s.outs[s.n-1], s.passes[s.n-1]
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
		if after != nil {
			after(len(pauses), cancel)
		}
	}
	code = watchLoop(ctx, 7*time.Second, forever, s.pass, sleeper, &out, &errb)
	return code, out.String(), errb.String(), pauses
}

func live() tickPass { return tickPass{live: true} }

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
	if !strings.Contains(errOut, "nothing taken here waits on the engine") {
		t.Errorf("stderr %q does not say why it stopped", errOut)
	}
}

func TestWatchStopsWhenNothingWaitsOnTheEngine(t *testing.T) {
	s := &script{t: t, outs: []string{"x  park: awaiting_human (gate)\n"}, passes: []tickPass{{}}}
	code, out, _, pauses := watchRun(t, false, s, nil)
	if code != 0 || out != "x  park: awaiting_human (gate)\n" || len(pauses) != 0 {
		t.Errorf("exit %d, stdout %q, %d pauses; want the last output, exit 0, no sleep", code, out, len(pauses))
	}
}

func TestWatchForeverOnlyStopsOnASignal(t *testing.T) {
	s := &script{t: t, outs: []string{"", "", "", ""}, passes: []tickPass{{quiet: true}, {quiet: true}, {quiet: true}, {quiet: true}}}
	code, _, errOut, pauses := watchRun(t, true, s, func(n int, cancel context.CancelFunc) {
		if n == 3 {
			cancel()
		}
	})
	if code != 0 || len(pauses) != 3 || s.n != 3 || !strings.Contains(errOut, "stopped") {
		t.Errorf("exit %d after %d passes and %d pauses, stderr %q; want 0 after 3 each", code, s.n, len(pauses), errOut)
	}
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
	if code := watchLoop(ctx, time.Second, false, pass, sleeper, &out, &errb); code != 0 || passes != 1 || out.String() != "launch builder\n" {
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

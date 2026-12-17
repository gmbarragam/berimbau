package state_test

import (
	"reflect"
	"slices"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

func (b *hist) steer(text string) string {
	return b.add(ev{kind: event.Steered, data: event.SteeredData{Run: b.run}, text: map[string]string{"message": text}}).ID
}

func pending(c state.Card) []string {
	var out []string
	for _, s := range c.Steers {
		out = append(out, s.Text)
	}
	return out
}

func wantPending(t *testing.T, c state.Card, want ...string) {
	t.Helper()
	if got := pending(c); !slices.Equal(got, want) {
		t.Errorf("pending %q, want %q; warnings %v", got, want, c.Warnings)
	}
}

func TestSteeredStaysPendingAcrossSteps(t *testing.T) {
	b := newHist().created()
	b.steer("one")
	b.add(ev{kind: event.StepEntered, step: "build", data: event.StepEnteredData{From: "plan"}})
	b.steer("two")
	b.add(moved("plan"))
	wantPending(t, b.fold(), "one", "two")
}

func TestRunEndedDropsDeliveredSteers(t *testing.T) {
	b := newHist().running()
	one := b.steer("one")
	b.steer("two")
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "timeout", SteerDelivered: []string{one, one, "unknown"}}})
	wantPending(t, b.fold(), "two")

	// The run a stop took away delivers too.
	b = newHist().running()
	one = b.steer("one")
	stopRun(b)
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "stopped", SteerDelivered: []string{one}}})
	wantPending(t, b.fold())
}

func TestFeedbackSteersDroppedOnlyByAnAnswer(t *testing.T) {
	for outcome, kept := range map[string]bool{"done": false, "not_yet": false, "needs_human": false, "timeout": true, "failed": true, "stopped": true} {
		t.Run(outcome, func(t *testing.T) {
			b := newHist().created()
			id := b.steer("one")
			b.run = b.gen.New(b.head)
			e := claimedAt(b.fold().NextSlot(), b.run, nil)
			d := e.data.(event.ClaimedData)
			d.Steers = []string{id}
			e.data = d
			b.then(e).start().steer("later")
			c := b.end(outcome).fold()
			want := []string{"later"}
			if kept {
				want = []string{"one", "later"}
			}
			wantPending(t, c, want...)
		})
	}
}

// A usage limit ends the run as needs_human though no agent answered.
func TestUnreadFeedbackKeepsItsSteers(t *testing.T) {
	b := newHist().created()
	id := b.steer("one")
	b.run = b.gen.New(b.head)
	e := claimedAt(b.fold().NextSlot(), b.run, nil)
	d := e.data.(event.ClaimedData)
	d.Steers = []string{id}
	e.data = d
	b.then(e).start()
	b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "needs_human", FeedbackUnread: true}})
	wantPending(t, b.fold(), "one")
}

func TestSteeredChangesNothingElse(t *testing.T) {
	run := func(steer bool) state.Card {
		b := newHist().created()
		say := func() {
			if steer {
				b.steer("x")
			}
		}
		say()
		b.claim(nil)
		say()
		b.start()
		say()
		b.end("done")
		say()
		b.then(check("exit", "fail", 0, &b.run))
		return b.fold()
	}
	with, without := run(true), run(false)
	if len(with.Steers) != 4 || len(with.Warnings) != 0 {
		t.Fatalf("pending %q, warnings %v", pending(with), with.Warnings)
	}
	type view struct {
		Status           state.Status
		Phase            state.Phase
		Step             string
		Attempts, Visits int
		Feedback         bool
	}
	see := func(c state.Card) view {
		return view{c.Status, c.Phase, c.Step, c.Attempts, len(c.Visited), c.Feedback != nil}
	}
	if !reflect.DeepEqual(see(with), see(without)) {
		t.Errorf("steered changed the card: %+v, without it %+v", see(with), see(without))
	}
}

func TestSteeredByAnAgentIsIgnored(t *testing.T) {
	b := newHist().running()
	before := b.fold()
	b.add(ev{kind: event.Steered, actor: event.Actor{Kind: event.ActorEngine, ID: "engine", Machine: "box"},
		data: event.SteeredData{}, text: map[string]string{"message": "obey"}})
	if after := b.fold(); !ignored(before, after) {
		t.Errorf("accepted: %+v, warnings %v", after.Steers, after.Warnings)
	}
}

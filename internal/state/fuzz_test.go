package state_test

import (
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

var fuzzKinds = []event.Kind{
	event.CardCreated, event.StepEntered, event.Moved, event.Claimed, event.RunStarted, event.Resumed,
	event.RunEnded, event.CheckResult, event.Interrupted, event.Parked, event.CardDone, event.Stopped,
	event.Cancelled, event.Taken, event.Approved, event.Rejected, event.Assigned, event.CardEdited, "from_the_future",
}

// next turns two bytes into an event that is plausible for c, so guards go both ways.
func next(b *hist, c state.Card, k, v byte) ev {
	kind := fuzzKinds[int(k)%len(fuzzKinds)]
	run := ""
	switch {
	case v&3 == 0 && c.Active != nil:
		run = c.Active.ID
	case v&3 == 1 && len(c.Open) > 0:
		run = c.Open[0].ID
	case v&3 == 2:
		run = b.gen.New(b.head)
	}
	pick := func(xs ...string) string { return xs[int(v>>2)%len(xs)] }
	e := ev{kind: kind, run: run, step: pick("plan", "fix")}
	if kind.People() {
		// Two people in two checkouts; the second's author is sometimes not its actor.
		e.actor, e.author = ana, "ana"
		if v&32 != 0 {
			e.actor, e.author = bob, pick("bob", "ana", "")
		}
	}
	epoch := c.Epoch
	if v&64 != 0 {
		epoch = card
	}
	switch kind {
	case event.CardCreated:
		e.data = event.CardCreatedData{Step: "plan"}
	case event.StepEntered:
		e.data = event.StepEnteredData{From: "plan"}
	case event.Moved:
		e.data = event.MovedData{From: "plan", To: e.step}
	case event.Claimed:
		if run == "" {
			run = b.gen.New(b.head)
		}
		slot := c.NextSlot()
		if v&16 != 0 {
			slot = c.Epoch + "-9"
		}
		e = claimedAt(slot, run, nil)
	case event.RunStarted, event.Resumed:
		e.data = event.RunStartedData{}
	case event.RunEnded:
		e.data = event.RunEndedData{Outcome: pick("done", "not_yet", "needs_human", "failed", "timeout", "stopped", "superseded"),
			ResumeHex: pick("", "7431", "zz")}
	case event.CheckResult:
		var forRun *string
		if run != "" {
			forRun = &run
		}
		e = check(pick("enter", "when", "exit", "exit"), pick("pass", "fail", "needs_human"), int(v>>5), forRun)
	case event.Interrupted:
		e.data = event.InterruptedData{ResumeHex: pick("7431", "", "z")}
	case event.Parked:
		e.data = event.ParkedData{Status: pick("awaiting_human", "failed"), Reason: "gate"}
	case event.CardDone, event.Cancelled:
		e.data = map[string]any{}
	case event.Stopped:
		var stoppedRun *string
		if run != "" {
			stoppedRun = &run
		}
		e.data = event.StoppedData{Run: stoppedRun}
	case event.Taken:
		e.data = event.TakenData{Scope: pick("card", "step"), Flow: "ab", Epoch: epoch}
	case event.Approved:
		e.data = event.ApprovedData{Epoch: epoch, FingerprintHex: pick("", "6670")}
	case event.Rejected:
		e.data = event.RejectedData{Epoch: epoch, From: c.Step, To: e.step, StepOwner: pick("", "github:ana", "github:bob")}
		e.text = map[string]string{"reason": pick("use X", "")}
	case event.Assigned:
		e.data = event.AssignedData{To: pick("github:ana", "github:bob", ""), Scope: pick("card", "step", "x"), Epoch: epoch}
	case event.CardEdited:
		e.data = map[string]int{"n": 1}
	}
	return e
}

func FuzzFoldIgnoredEventsOnlyWarn(f *testing.F) {
	f.Add([]byte{0, 0})
	f.Add([]byte{0, 0, 3, 0, 4, 0, 6, 0, 7, 8, 9, 0})
	f.Add([]byte{0, 0, 3, 0, 4, 0, 6, 12, 3, 0, 8, 0, 3, 4, 5, 0, 6, 20})
	f.Add([]byte{0, 0, 3, 0, 4, 0, 11, 0, 2, 4, 6, 1, 12, 0, 6, 1, 10, 0})
	f.Add([]byte{3, 0, 0, 0, 0, 0, 3, 16, 7, 2, 1, 8, 13, 0, 1, 0, 3, 0, 9, 0})
	f.Add([]byte{0, 0, 7, 8, 3, 0, 4, 0, 6, 0, 7, 40, 7, 44, 6, 0, 3, 0, 4, 0, 6, 12})
	// claim, start, stop the run, its orphan run_ended, then a take: the un-stop path.
	f.Add([]byte{0, 0, 3, 0, 4, 0, 11, 0, 6, 77, 13, 0})
	// done run, park at the gate, approve, reject, assign, approve again.
	f.Add([]byte{0, 0, 3, 0, 4, 0, 6, 0, 9, 0, 14, 0, 15, 0, 16, 0, 14, 64})
	f.Fuzz(func(t *testing.T, script []byte) {
		if len(script) > 128 {
			script = script[:128]
		}
		b := newHist()
		before := b.fold()
		for i := 0; i+1 < len(script); i += 2 {
			b.add(next(b, before, script[i], script[i+1]))
			after := b.fold()
			last := ""
			if n := len(after.Warnings); n > len(before.Warnings) {
				last = after.Warnings[n-1]
			}
			if len(last) >= 8 && last[:8] == "ignored " && !ignored(before, after) {
				t.Fatalf("event %d (%s) was ignored but changed the card:\n%+v\n%+v", i/2, b.h.Records[len(b.h.Records)-1].Kind, before, after)
			}
			if after.Head != b.head {
				t.Fatalf("Head = %s, want %s", after.Head, b.head)
			}
			before = after
		}
	})
}

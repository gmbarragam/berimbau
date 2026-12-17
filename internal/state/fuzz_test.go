package state_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/state"
)

var fuzzKinds = []event.Kind{
	event.CardCreated, event.StepEntered, event.Moved, event.Claimed, event.RunStarted, event.Resumed,
	event.RunEnded, event.CheckResult, event.Interrupted, event.Parked, event.CardDone, event.Stopped, event.Steered,
	event.Cancelled, event.Taken, event.Approved, event.Rejected, event.Assigned, event.CardEdited, "from_the_future",
}

// next turns two bytes into an event that is plausible for c, so guards go both ways.
// k picks the kind. In v, bits 0-1 pick the run, bits 2 and up feed pick, bit 4 spoils a
// claim's slot, bit 5 picks the second checkout, bit 6 a stale epoch and bit 7 an auto
// take. The corpus in testdata is written in these bytes.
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
		slot := c.NextSlot()
		if v&16 != 0 {
			slot = c.Epoch + "-9"
		}
		// The engine never reuses a run id.
		e = claimedAt(slot, b.gen.New(b.head), nil)
		from := ana
		if v&32 != 0 {
			from = bob
		}
		e.actor.Machine, e.actor.Checkout = from.Machine, from.Checkout
		e.author = pick("", "ana", "bob")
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
		e.data = event.TakenData{Scope: pick("card", "step"), Flow: "ab", Epoch: epoch, Auto: v&128 != 0}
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

// model is what the history says about a card, kept next to the fold and updated only
// from accepted events. It states each rule in its own words and never folds.
type model struct {
	run, checkout string       // the run the card waits on and who claimed it; "" when none
	stoppedFrom   *state.Place // where the card was before the accepted stop
	claimedIn     map[string]string
}

func running(s state.Status, p state.Phase) bool {
	return s == state.Running && (p == state.Claimed || p == state.Agent)
}

// step takes one accepted record and returns the invariant it broke, or "".
func (m *model) step(before, after state.Card, r eventlog.Record) string {
	switch r.Kind {
	case event.Claimed:
		if m.run != "" {
			return "1 one launcher: a claim was accepted while run " + m.run + " is waited on"
		}
		m.run, m.checkout = *r.Run, r.Actor.Checkout
		m.claimedIn[*r.Run] = r.Actor.Checkout
		return consentFollows(before, after, r)
	case event.RunStarted, event.Resumed:
		// A park or a done keeps the run active, so its start may bring it back.
		m.run, m.checkout = *r.Run, m.claimedIn[*r.Run]
	case event.RunEnded, event.Interrupted:
		if r.Run != nil && *r.Run == m.run {
			m.run, m.checkout = "", ""
		}
	case event.Stopped:
		m.run, m.checkout = "", ""
		if before.Status != state.Stopped {
			m.stoppedFrom = &state.Place{Status: before.Status, Phase: before.Phase, Reason: before.Reason, Detail: before.Detail}
		}
	case event.StepEntered, event.Moved, event.Rejected, event.Parked, event.CardDone, event.Cancelled:
		m.run, m.checkout = "", ""
	case event.Taken:
		return m.take(before, after, r)
	case event.CheckResult:
		return checkAccepted(before, r)
	}
	return ""
}

func (m *model) take(before, after state.Card, r eventlog.Record) string {
	if running(before.Status, before.Phase) &&
		(after.Status != before.Status || after.Phase != before.Phase || !reflect.DeepEqual(after.Active, before.Active)) {
		return "3 a take never resets a running card"
	}
	if before.Active != nil && before.Active.Checkout != r.Actor.Checkout {
		return "3 a take of a card with an active run came from another checkout"
	}
	if before.Status != state.Stopped {
		return ""
	}
	from, last := *m.stoppedFrom, before.LastRun
	want := from
	switch {
	case running(from.Status, from.Phase):
		want = state.Place{Status: state.Idle, Phase: state.Enter}
		if last != nil && last.ID == before.StoppedRun && last.ResumeToken != "" && last.Checkout == r.Actor.Checkout {
			want.Status = state.Interrupted
		}
	case (from.Status == state.Interrupted || (from.Status == state.Running && from.Phase == state.Exit)) &&
		last != nil && last.Checkout != r.Actor.Checkout:
		want = state.Place{Status: state.Idle, Phase: state.Enter}
	}
	if got := (state.Place{Status: after.Status, Phase: after.Phase, Reason: after.Reason, Detail: after.Detail}); got != want {
		return "4 a take of a stopped card returns it to where it was: want " + string(want.Status) + "/" + string(want.Phase) +
			", got " + string(got.Status) + "/" + string(got.Phase)
	}
	return ""
}

func consentFollows(before, after state.Card, r eventlog.Record) string {
	want := before.Consent
	if k := before.Consent; k != nil && k.Auto && k.Checkout != r.Actor.Checkout {
		moved := *k
		moved.Machine, moved.Checkout = r.Actor.Machine, r.Actor.Checkout
		if r.Author != "" && !state.SameLogin(r.Author, k.By) {
			moved.By = r.Author
		}
		want = &moved
	}
	if !reflect.DeepEqual(after.Consent, want) {
		w, _ := json.Marshal(want)
		return "5 consent follows the claim: want " + string(w)
	}
	return ""
}

func checkAccepted(before state.Card, r eventlog.Record) string {
	var d event.CheckResultData
	if err := json.Unmarshal(r.Data, &d); err != nil {
		return "6 check results: " + err.Error()
	}
	switch d.Phase {
	case "exit":
		checksOnly := before.Status == state.Idle && before.Phase == state.Enter && d.ForRun == nil
		if before.Phase != state.Exit && !checksOnly {
			return "6 check results: an exit result was accepted outside phase exit and a checks-only step"
		}
	case "enter", "when":
		if before.Phase != state.Enter {
			return "6 check results: an " + d.Phase + " result was accepted outside phase enter"
		}
	default:
		return "6 check results: phase " + d.Phase + " was accepted"
	}
	return ""
}

// holds returns the invariant that does not hold on the card after any event, or "".
func (m *model) holds(h eventlog.History, c state.Card) string {
	if m.run != "" && (!running(c.Status, c.Phase) || c.Active == nil || c.Active.ID != m.run || c.Active.Checkout != m.checkout) {
		return "1 one launcher: the card does not wait on run " + m.run + " of checkout " + m.checkout
	}
	if running(c.Status, c.Phase) && c.Active == nil {
		return "2 a running card has an active run"
	}
	// h is a copy: giving it skips leaves the caller's history alone.
	h.Skipped = []eventlog.Skip{{Path: "cards/" + card + "/events/x.md", Why: eventlog.TamperedUnrecoverable}}
	got := state.Fold(h)
	switch {
	case c.Phase == state.Closed && !reflect.DeepEqual(got, c):
		return "7 tamper: a closed card changed"
	case c.Phase != state.Closed && (got.Status != state.AwaitingHuman || got.Phase != state.Held || got.Reason != state.ReasonLogTampered):
		return "7 tamper: an open card is not held log_tampered"
	}
	h.Skipped = []eventlog.Skip{{Path: "cards/" + card + "/notes.md", Why: eventlog.UnknownLayout}}
	if !reflect.DeepEqual(state.Fold(h), c) {
		return "7 tamper: an unknown layout changed the card"
	}
	return ""
}

func FuzzFoldModel(f *testing.F) {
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
		m := &model{claimedIn: map[string]string{}}
		before := b.fold()
		for i := 0; i+1 < len(script); i += 2 {
			r := b.add(next(b, before, script[i], script[i+1]))
			after := b.fold()
			fail := func(why string) {
				t.Helper()
				was, _ := json.Marshal(before)
				is, _ := json.Marshal(after)
				t.Fatalf("invariant %s\nevent %d (%s)\nbefore %s\nafter  %s", why, i/2, r.Kind, was, is)
			}
			last := ""
			if n := len(after.Warnings); n > len(before.Warnings) {
				last = after.Warnings[n-1]
			}
			if strings.HasPrefix(last, "ignored ") {
				if !ignored(before, after) {
					fail("0 an ignored event changes nothing")
				}
			} else if why := m.step(before, after, r); why != "" {
				fail(why)
			}
			if after.Head != b.head {
				fail("0 Head is the last record " + b.head)
			}
			if why := m.holds(b.h, after); why != "" {
				fail(why)
			}
			before = after
		}
	})
}

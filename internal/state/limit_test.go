package state_test

import (
	"slices"
	"testing"

	"berimbau/internal/event"
	"berimbau/internal/state"
)

func (b *hist) limit() *hist {
	b.add(ev{kind: event.RunLimited, run: b.run, data: event.RunEndedData{Outcome: event.OutcomeLimited, FeedbackUnread: true}})
	return b
}

func TestRunLimitedFold(t *testing.T) {
	b := newHist().created()
	b.steer("mind the port")
	b.claim(nil).start()
	b.limit()
	c := b.fold()
	if c.Status != state.Idle || c.Phase != state.Enter || c.Attempts != 0 || c.Limits != 1 || c.Active != nil || len(c.Open) != 0 {
		t.Fatalf("%+v", c)
	}
	if c.LastRun == nil || c.LastRun.ID != b.run || !slices.Equal(pending(c), []string{"mind the port"}) || len(c.Warnings) != 0 {
		t.Fatalf("last run %+v, steers %v, warnings %q", c.LastRun, pending(c), c.Warnings)
	}
	b.limit()
	if c := b.fold(); c.Limits != 1 || len(c.Warnings) != 1 {
		t.Fatalf("a second end of a closed run: limits %d, warnings %q", c.Limits, c.Warnings)
	}
}

// A resumed run that a limit refuses had no agent work, so it gives its resume back.
func TestLimitedResumeSpendsNoResume(t *testing.T) {
	b := newHist().created()
	b.claim(nil).start()
	first := b.run
	b.add(ev{kind: event.Interrupted, run: b.run, data: event.InterruptedData{}})
	b.claim(&first)
	b.add(ev{kind: event.Resumed, run: b.run, data: event.RunStartedData{ResumeOf: &first}})
	if c := b.fold(); c.Resumes != 1 {
		t.Fatalf("resumes %d; warnings %q", c.Resumes, c.Warnings)
	}
	b.limit()
	if c := b.fold(); c.Resumes != 0 || c.Limits != 1 {
		t.Fatalf("resumes %d, limits %d; warnings %q", c.Resumes, c.Limits, c.Warnings)
	}
}

func TestLimitsReset(t *testing.T) {
	for name, after := range map[string]func(*hist){
		"run_ended": func(b *hist) {
			b.claim(nil).start()
			b.add(ev{kind: event.RunEnded, run: b.run, data: event.RunEndedData{Outcome: "failed"}})
		},
		"moved": func(b *hist) { b.then(moved("fix")) },
		"rejected": func(b *hist) {
			b.then(ev{kind: event.Rejected, actor: ana, author: "ana", text: map[string]string{"reason": "again"},
				data: event.RejectedData{Epoch: b.fold().Epoch, From: "plan", To: "plan"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newHist().created()
			b.claim(nil).start().limit()
			b.claim(nil).start().limit()
			if c := b.fold(); c.Limits != 2 {
				t.Fatalf("limits %d", c.Limits)
			}
			after(b)
			if c := b.fold(); c.Limits != 0 {
				t.Errorf("limits %d; warnings %q", c.Limits, c.Warnings)
			}
		})
	}
}

func TestStoppedRunLimited(t *testing.T) {
	b := newHist().created()
	b.claim(nil).start()
	b.add(ev{kind: event.Stopped, actor: ana, author: "ana", data: event.StoppedData{Run: &b.run}})
	b.limit()
	if c := b.fold(); c.Status != state.Stopped || c.Limits != 1 || len(c.Open) != 0 || c.LastRun == nil || c.LastRun.Ended == nil {
		t.Fatalf("%+v; warnings %q", c, c.Warnings)
	}
}

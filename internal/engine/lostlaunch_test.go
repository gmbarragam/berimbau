package engine_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"berimbau/internal/contract"
	"berimbau/internal/engine"
	"berimbau/internal/event"
	"berimbau/internal/proc"
	"berimbau/internal/state"
)

const maxOneResume = `
[[step]]
id = "work"
agents = [{ name = "ok" }]
max_resumes = 1
`

// claimsOf counts the claims in a card's log.
func claimsOf(v engine.View) int {
	n := 0
	for _, r := range v.Records {
		if r.Kind == event.Claimed {
			n++
		}
	}
	return n
}

// A launch that dies after the claim, tick after tick, uses up max_resumes: the card
// parks resumes_exhausted instead of being claimed again for ever.
func TestLostLaunchesParkTheCardAtMaxResumes(t *testing.T) {
	b := newBench(t, maxOneResume, map[string]string{"agents/ok": "true"})
	c := b.newCard("")
	b.hook = func(p string) {
		if p == "after claimed" {
			panic(crash(p))
		}
	}
	for range 5 {
		survive(func() { b.tick() })
	}
	v := b.view(c.ID)
	if v.Card.Status != state.AwaitingHuman || v.Card.Reason != engine.ReasonResumesExhausted {
		t.Fatalf("status %s reason %q resumes %d after %d claims; want awaiting_human %s",
			v.Card.Status, v.Card.Reason, v.Card.Resumes, claimsOf(v), engine.ReasonResumesExhausted)
	}
	if got := claimsOf(v); got != 3 {
		t.Errorf("%d claims; want the first launch and max_resumes+1 lost resumes", got)
	}
}

// A supervisor that cannot start parks the card with the launch error as the detail.
func TestBrokenSupervisorParksWithTheLaunchError(t *testing.T) {
	b := newBench(t, maxOneResume, map[string]string{"agents/ok": "true"})
	c := b.newCard("")
	b.deps.Supervisor = []string{filepath.Join(t.TempDir(), "no-such-supervisor")}
	seen := map[string]bool{}
	for range 6 {
		// The tick reports the launch error; the card is judged by its log.
		if _, err := b.engine().Tick(ctx); err != nil {
			t.Fatal(err)
		}
		v := b.view(c.ID)
		if v.Card.Status == state.AwaitingHuman {
			break
		}
		for _, r := range v.Records {
			if r.Kind == event.Claimed && !seen[*r.Run] {
				seen[*r.Run] = true
				b.expireLaunch(c.ID, *r.Run)
			}
		}
	}
	v := b.view(c.ID)
	if v.Card.Status != state.AwaitingHuman || v.Card.Reason != engine.ReasonResumesExhausted {
		t.Fatalf("status %s reason %q after %d claims; want awaiting_human %s",
			v.Card.Status, v.Card.Reason, claimsOf(v), engine.ReasonResumesExhausted)
	}
	if !strings.Contains(v.Card.Detail, "no-such-supervisor") {
		t.Errorf("detail %q does not name the launch error", v.Card.Detail)
	}
}

// expireLaunch puts the launch window of a run in the past, so the next tick finds the
// claim lost without waiting for it.
func (b *bench) expireLaunch(card, run string) {
	b.t.Helper()
	dir := filepath.Join(b.root, ".berimbau", "runs", card, run)
	spec, err := contract.ReadSpec(dir)
	if err != nil {
		b.t.Fatal(err)
	}
	now, err := proc.Now()
	if err != nil {
		b.t.Fatal(err)
	}
	spec.LaunchByMono = now.Add(-time.Minute)
	if err := contract.WriteSpec(dir, spec); err != nil {
		b.t.Fatal(err)
	}
}

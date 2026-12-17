package engine_test

import (
	"path/filepath"
	"testing"

	"berimbau/internal/contract"
	"berimbau/internal/state"
)

// An exit.json written before the resource numbers existed still finishes its run.
func TestOldExitFinishesTheRun(t *testing.T) {
	t.Parallel()
	b := perStepBench(t, fixOnly)
	card := b.newCard("").ID
	b.tick()
	run := b.view(card).Card.Active.ID
	b.exitRun(card, "0")
	exit := filepath.Join(b.root, ".berimbau", "runs", card, run, contract.ExitFile)
	write(t, exit, `{"code":0,"signal":"","err":"","timed_out":false,"stopped":false,"killed":false,"ended_at":"2026-12-13T10:00:00Z"}`)
	if ex, err := contract.ReadExit(filepath.Dir(exit)); err != nil || ex.Resources != nil {
		t.Fatalf("the old exit.json reads as %+v, %v", ex, err)
	}
	b.tick()
	b.wantStatus(card, state.Done)
}

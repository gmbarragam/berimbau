package cli

import (
	"testing"

	"berimbau/internal/engine"
	"berimbau/internal/state"
)

// Time alone clears usage_wait, so tick --watch stays for that card.
func TestWatchStaysForAUsageWait(t *testing.T) {
	v := engine.View{Card: state.Card{Status: state.Idle}, Hold: &engine.Hold{Reason: engine.HoldUsageWait}}
	if !waitsOnEngine(v) {
		t.Error("the watch would stop with a card waiting for a usage limit")
	}
	v.Hold.Reason = engine.HoldNeedsTake
	if waitsOnEngine(v) {
		t.Error("needs_take waits on a person")
	}
}

package engine_test

import (
	"strings"
	"testing"

	"berimbau/internal/state"
)

// A run that really outlives a short timeout (the supervisor's own timer ends it) is a
// timeout that uses its attempt, so a card with max_attempts = 1 parks.
func TestRunPastShortTimeoutUsesTheAttemptAndParks(t *testing.T) {
	t.Parallel()
	b := newBench(t, noteBoard+"max_attempts = 1\n", map[string]string{"agents/work": `exec sleep 30`})
	c := b.until(b.newCard("").ID, "awaiting_human", is(state.AwaitingHuman))
	if got := outcomes(t, b.view(c.ID)); strings.Join(got, ",") != "timeout" {
		t.Fatalf("outcomes %v", got)
	}
}

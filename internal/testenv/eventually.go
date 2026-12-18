package testenv

import "time"

const (
	// PollEvery is how often Eventually looks at its condition. A test that waits for a
	// process or a file sees it within one interval of it happening.
	PollEvery = 10 * time.Millisecond
	// EventuallyDeadline is how long Eventually waits when the caller names none. It is
	// a bound for a loaded CI machine, not a time the wait is expected to take.
	EventuallyDeadline = 20 * time.Second
)

// T is what Eventually needs of a *testing.T, so that a fake can stand in for it.
type T interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Eventually polls cond every PollEvery until it holds, and fails the test when it
// still does not after EventuallyDeadline. what names the wait in the failure.
func Eventually(t T, what string, cond func() bool) {
	t.Helper()
	EventuallyWithin(t, EventuallyDeadline, what, cond)
}

// EventuallyWithin is Eventually with the deadline given. The condition is checked once
// more when the deadline is reached, so a wait that ends exactly at it still passes.
func EventuallyWithin(t T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	if cond == nil {
		t.Fatalf("testenv.Eventually(%q): the condition is nil", what)
		return
	}
	end := time.Now().Add(within)
	for {
		if cond() {
			return
		}
		left := time.Until(end)
		if left <= 0 {
			break
		}
		time.Sleep(min(PollEvery, left))
	}
	t.Fatalf("gave up after %s waiting for %s", within, what)
}

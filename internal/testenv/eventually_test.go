package testenv

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// fakeT records what Eventually reports, so a failure can be a result.
type fakeT struct{ failures []string }

func (f *fakeT) Helper() {}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

// shortDeadline is long enough for a few polls and short enough to keep the tests fast.
const shortDeadline = 200 * time.Millisecond

func TestEventuallyReturnsWhenConditionHolds(t *testing.T) {
	var f fakeT
	polls := 0
	start := time.Now()
	EventuallyWithin(&f, time.Minute, "the third poll", func() bool { polls++; return polls == 3 })
	if len(f.failures) > 0 {
		t.Fatalf("failed: %v", f.failures)
	}
	if polls != 3 {
		t.Fatalf("polled %d times, want 3", polls)
	}
	if took := time.Since(start); took > 20*PollEvery {
		t.Fatalf("took %s for three polls", took)
	}
}

func TestEventuallyFailsAtDeadline(t *testing.T) {
	var f fakeT
	start := time.Now()
	EventuallyWithin(&f, shortDeadline, "the moon", func() bool { return false })
	if took := time.Since(start); took < shortDeadline || took > 10*shortDeadline {
		t.Fatalf("gave up after %s, want about %s", took, shortDeadline)
	}
	if len(f.failures) != 1 || !strings.Contains(f.failures[0], "the moon") {
		t.Fatalf("failures %q, want one that names what was waited for", f.failures)
	}
}

func TestEventuallyChecksOnceMore(t *testing.T) {
	var f fakeT
	start := time.Now()
	EventuallyWithin(&f, shortDeadline, "the edge", func() bool { return time.Since(start) >= shortDeadline })
	if len(f.failures) > 0 {
		t.Fatalf("failed although the condition held at the deadline: %v", f.failures)
	}
}

func TestEventuallyNilConditionIsReported(t *testing.T) {
	var f fakeT
	EventuallyWithin(&f, shortDeadline, "nothing", nil)
	if len(f.failures) != 1 || !strings.Contains(f.failures[0], "nil") {
		t.Fatalf("failures %q, want one about the nil condition", f.failures)
	}
}

func TestEventuallyUsesTheDefaultDeadline(t *testing.T) {
	var f fakeT
	Eventually(&f, "now", func() bool { return true })
	if len(f.failures) > 0 {
		t.Fatalf("failed: %v", f.failures)
	}
}

// Package stamp holds the type of the wall-clock times berimbau stores. WSL's wall
// clock steps back, so two stored times do not say what happened first: order by
// event id, or by proc.Instant. A Wall therefore cannot be ordered or subtracted;
// WallClock is the one way out, and guard_test.go lists who may take it.
package stamp

import "time"

// Wall is a wall-clock time read from or written to a record. Its JSON is
// time.Time's.
type Wall struct {
	// Not methods: they make t.Compare(u) fail to compile with the fix in the message.
	// They stay ahead of t: a trailing zero-size field adds padding.
	Compare, Before, After, Sub orderByEventIDOrProcInstant
	t                           time.Time
}

type orderByEventIDOrProcInstant struct{}

// Of is t as a stored stamp, without its monotonic reading, which no record keeps.
func Of(t time.Time) Wall { return Wall{t: t.Round(0)} }

// IsZero reports whether w holds no time.
func (w Wall) IsZero() bool { return w.t.IsZero() }

// Equal reports whether w and u are the same instant: identity, not order.
func (w Wall) Equal(u Wall) bool { return w.t.Equal(u.t) }

// Add is w shifted by d.
func (w Wall) Add(d time.Duration) Wall { return Wall{t: w.t.Add(d)} }

// Local is w in the local time zone, for display.
func (w Wall) Local() Wall { return Wall{t: w.t.Local()} }

// UTC is w in UTC, for display.
func (w Wall) UTC() Wall { return Wall{t: w.t.UTC()} }

// Format is w in a time.Time layout, for display.
func (w Wall) Format(layout string) string { return w.t.Format(layout) }

func (w Wall) String() string { return w.t.String() }

// MarshalJSON writes what time.Time writes.
func (w Wall) MarshalJSON() ([]byte, error) { return w.t.MarshalJSON() }

// UnmarshalJSON reads what time.Time reads.
func (w *Wall) UnmarshalJSON(b []byte) error { return w.t.UnmarshalJSON(b) }

// WallClock is the time.Time inside. Do not order or compare stored stamps with it:
// order by event id, or by proc.Instant (proc.Now, Instant.Reached). A new use
// needs an entry, with its reason, in guard_test.go.
func (w Wall) WallClock() time.Time { return w.t }

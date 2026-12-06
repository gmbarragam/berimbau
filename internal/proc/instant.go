package proc

import "time"

// Instant is a point on a clock that the wall clock cannot move: nanoseconds on the
// host's monotonic clock, named by the boot they were read in. It survives JSON and
// is comparable across processes. Nothing from an earlier boot is still running, so
// an Instant of another boot has always passed.
type Instant struct {
	Boot  string `json:"boot"`
	Nanos int64  `json:"nanos"`
}

// Now reads the monotonic clock of this boot. It fails when the boot id is unreadable.
func Now() (Instant, error) { return now() }

// IsZero is true for an Instant never set, such as a spec.json written by a binary
// that predates it.
func (i Instant) IsZero() bool { return i.Boot == "" }

// Add moves i by d on the same boot.
func (i Instant) Add(d time.Duration) Instant {
	i.Nanos += int64(d)
	return i
}

// Reached is true once now is at or after i. An i from another boot has always been
// reached.
func (i Instant) Reached(now Instant) bool {
	return i.Boot != now.Boot || now.Nanos >= i.Nanos
}

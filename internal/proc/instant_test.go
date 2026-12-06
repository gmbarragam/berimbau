package proc

import (
	"testing"
	"time"
)

func TestInstantReached(t *testing.T) {
	now, err := Now()
	if err != nil {
		t.Fatal(err)
	}
	later, _ := Now()
	if later.Nanos < now.Nanos {
		t.Fatal("the monotonic clock went backwards")
	}
	for _, c := range []struct {
		name string
		at   Instant
		want bool
	}{
		{"ahead", now.Add(time.Minute), false},
		{"behind", now.Add(-time.Minute), true},
		{"exactly now", now, true},
		{"an earlier boot, however far ahead", Instant{Boot: "other", Nanos: now.Nanos + int64(time.Hour)}, true},
	} {
		if got := c.at.Reached(now); got != c.want {
			t.Errorf("%s: Reached = %v, want %v", c.name, got, c.want)
		}
	}
}

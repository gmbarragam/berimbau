package tiny

import "testing"

func TestAbsNegative(t *testing.T) {
	if got := Abs(-3); got != 3 {
		t.Fatalf("Abs(-3) = %d", got)
	}
}

// TestUseless runs code and asserts nothing, so it kills nothing.
func TestUseless(t *testing.T) {
	Abs(1)
}

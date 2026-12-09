package hog

import "testing"

func TestGrow(t *testing.T) {
	if got := Grow(3); got != 3 {
		t.Fatalf("Grow(3) = %d", got)
	}
}

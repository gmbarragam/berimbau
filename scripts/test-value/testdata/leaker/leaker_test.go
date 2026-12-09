package leaker

import "testing"

func TestLeak(t *testing.T) {
	if !Leak() {
		t.Fatal("no leak")
	}
}

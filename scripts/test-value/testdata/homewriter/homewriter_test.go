package homewriter

import "testing"

func TestMark(t *testing.T) {
	if !Mark() {
		t.Fatal("no mark")
	}
}

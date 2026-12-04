package proc

import "testing"

func TestParseStatCountsFromTheLastParen(t *testing.T) {
	line := "4242 (a) (b c) d) S 1 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 987654 1000 200\n"
	state, start, ok := parseStat([]byte(line))
	if !ok || state != "S" || start != "987654" {
		t.Fatalf("parseStat = %q, %q, %v", state, start, ok)
	}
	if _, _, ok := parseStat([]byte("4242 (truncated")); ok {
		t.Fatal("parsed a line without a closing paren")
	}
}

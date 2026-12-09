package cli_test

import "testing"

func TestProbe(t *testing.T) {
	r := activeBoard(t)
	r.ok("new", "x", "--take")
	t.Log(r.ok("status", "--all"))
	t.Log(r.ok("tick"))
	t.Log(r.ok("status", "--all"))
}

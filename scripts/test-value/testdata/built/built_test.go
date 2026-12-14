package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBuiltBinary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "built")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin).Output()
	if err != nil || string(out) != "42\n" {
		t.Fatalf("got %q, %v", out, err)
	}
}

// Package leaker's test writes into its own directory, as a test that forgot
// t.TempDir would.
package leaker

import "os"

// Leak writes a file in the current directory.
func Leak() bool { return os.WriteFile("leaked-by-test", []byte("x"), 0o644) == nil }

package lessons

import "strings"

// Normalize is Lines joined, the form the normalization tests compare.
func Normalize(s string) string { return strings.Join(Lines(s), "\n") }

// Package tiny is the measured package of test-value's own tests.
package tiny

// Abs is the absolute value of n.
func Abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Same reports whether a equals b.
func Same(a, b int) bool {
	return a == b
}

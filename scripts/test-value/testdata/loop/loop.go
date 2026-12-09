// Package loop hangs under exactly one mutant: `done = true` turned to false.
package loop

// Count counts up to n.
func Count(n int) int {
	i := 0
	done := false
	for !done {
		i++
		if i >= n {
			done = true
		}
	}
	return i
}

// Package hog balloons under one mutant: `grow := false` turned to true. It
// stops by itself at a hard ceiling, so even with no cap it cannot take the
// machine down.
package hog

import "time"

const (
	chunk   = 16 << 20
	ceiling = 512 << 20
	// pause follows each chunk, so the growth rate does not depend on the
	// machine. It is twice the watcher's pollEvery: at most one chunk (two with
	// scheduling jitter) lands between two polls.
	pause = 100 * time.Millisecond
)

var sink [][]byte

// Grow returns n; the mutant also allocates, touching every page, at a bounded
// rate until the ceiling.
func Grow(n int) int {
	grow := false
	total := 0
	for grow && total < ceiling {
		b := make([]byte, chunk)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		sink = append(sink, b)
		total += chunk
		time.Sleep(pause)
	}
	return n
}

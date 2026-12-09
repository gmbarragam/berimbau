// Package hog balloons under one mutant: `grow := false` turned to true. It
// stops by itself at a hard ceiling, so even with no cap it cannot take the
// machine down.
package hog

const (
	chunk   = 16 << 20
	ceiling = 512 << 20
)

var sink [][]byte

// Grow returns n; the mutant also allocates, touching every page, until the
// ceiling.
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
	}
	return n
}

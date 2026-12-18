package cli_test

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/cli"
)

// benchTick is how long each fake board's tick takes in BenchmarkServeOnePass.
const benchTick = 5 * time.Millisecond

// BenchmarkServeOnePass is one `serve --once` pass over several boards whose ticks each
// take benchTick: one after another it costs boards*benchTick, at the same time about
// benchTick.
func BenchmarkServeOnePass(b *testing.B) {
	for _, n := range []int{1, 4, 8} {
		paths := make([]string, n)
		for i := range paths {
			paths[i] = fmt.Sprintf("/board%d", i)
		}
		b.Run(fmt.Sprintf("boards=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				code := cli.ServeLoop(context.Background(), time.Second, true, fixed(paths...),
					func(boards.Board) error { time.Sleep(benchTick); return nil }, noSleep, &bytes.Buffer{})
				if code != 0 {
					b.Fatalf("exit %d", code)
				}
			}
		})
	}
}

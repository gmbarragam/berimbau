package engine_test

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"
)

// pb splits one protobuf message into its fields.
func pb(b []byte, f func(num int, v uint64, sub []byte)) {
	for len(b) > 0 {
		k, n := binary.Uvarint(b)
		b = b[n:]
		v, n := binary.Uvarint(b)
		b = b[n:]
		switch k & 7 {
		case 0:
			f(int(k>>3), v, nil)
		case 2:
			f(int(k>>3), 0, b[:v])
			b = b[v:]
		}
	}
}

func uints(v uint64, sub []byte) []uint64 {
	if sub == nil {
		return []uint64{v}
	}
	var out []uint64
	for len(sub) > 0 {
		x, n := binary.Uvarint(sub)
		out, sub = append(out, x), sub[n:]
	}
	return out
}

func TestZZProfile(t *testing.T) {
	b := idleBoard(t, 60, 8)
	var buf bytes.Buffer
	if err := pprof.StartCPUProfile(&buf); err != nil {
		t.Fatal(err)
	}
	ticks := 0
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); ticks++ {
		b.tick()
	}
	pprof.StopCPUProfile()
	z, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(z)
	type sample struct {
		locs []uint64
		ns   uint64
	}
	var samples []sample
	var strs []string
	locs, names := map[uint64][]uint64{}, map[uint64]uint64{}
	pb(raw, func(num int, _ uint64, sub []byte) {
		switch num {
		case 2:
			var s sample
			var vals []uint64
			pb(sub, func(n int, v uint64, x []byte) {
				if n == 1 {
					s.locs = append(s.locs, uints(v, x)...)
				} else if n == 2 {
					vals = append(vals, uints(v, x)...)
				}
			})
			s.ns = vals[len(vals)-1]
			samples = append(samples, s)
		case 4:
			var id uint64
			var fns []uint64
			pb(sub, func(n int, v uint64, x []byte) {
				if n == 1 {
					id = v
				} else if n == 4 {
					pb(x, func(n int, v uint64, _ []byte) {
						if n == 1 {
							fns = append(fns, v)
						}
					})
				}
			})
			locs[id] = fns
		case 5:
			var id, name uint64
			pb(sub, func(n int, v uint64, _ []byte) {
				if n == 1 {
					id = v
				} else if n == 2 {
					name = v
				}
			})
			names[id] = name
		case 6:
			strs = append(strs, string(sub))
		}
	})
	cum := map[string]uint64{}
	var total uint64
	for _, s := range samples {
		total += s.ns
		seen := map[string]bool{}
		for _, l := range s.locs {
			for _, f := range locs[l] {
				if n := strs[names[f]]; !seen[n] {
					seen[n] = true
					cum[n] += s.ns
				}
			}
		}
	}
	var top []string
	for n := range cum {
		if strings.Contains(n, "berimbau/") && !strings.Contains(n, "_test.") {
			top = append(top, n)
		}
	}
	slices.SortFunc(top, func(a, b string) int { return int(int64(cum[b]) - int64(cum[a])) })
	t.Logf("%d ticks, %.1fs of CPU sampled", ticks, float64(total)/1e9)
	for _, n := range top[:min(16, len(top))] {
		t.Logf("%5.1f%% cum  %s", 100*float64(cum[n])/float64(total), n)
	}
}

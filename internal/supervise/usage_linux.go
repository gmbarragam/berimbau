package supervise

import (
	"os"
	"strconv"
	"strings"
)

// maxRSSUnit is the unit of ru_maxrss: KiB on Linux.
const maxRSSUnit = 1024

// load1 is the machine's one-minute load average, nil when it cannot be read.
func load1() *float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	first, _, _ := strings.Cut(string(b), " ")
	v, err := strconv.ParseFloat(first, 64)
	if err != nil {
		return nil
	}
	return &v
}

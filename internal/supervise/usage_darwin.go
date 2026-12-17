package supervise

// maxRSSUnit is the unit of ru_maxrss: bytes on macOS.
const maxRSSUnit = 1

// load1 is nil on macOS: the standard library cannot read vm.loadavg.
func load1() *float64 { return nil }

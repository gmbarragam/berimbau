package proc

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"sync"
)

var bootID = sync.OnceValue(func() string {
	b, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(b))
})

// token is <boot_id>:<starttime>, starttime being field 22 of /proc/<pid>/stat.
func token(pid int) (string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	state, start, ok := parseStat(b)
	if !ok {
		return "", false
	}
	return bootID() + ":" + start, state != "Z" && state != "X"
}

// parseStat reads the state (field 3) and starttime (field 22) of a stat line. The
// command name (field 2) may hold spaces and parentheses, so fields are counted
// from its closing parenthesis, the last one on the line.
func parseStat(b []byte) (state, start string, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return "", "", false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return "", "", false
	}
	return f[0], f[19], true
}

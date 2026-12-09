//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
)

// memCapSupported says the platform can measure a process group's memory.
const memCapSupported = true

// groupRSS sums the resident memory of every process in group pgid by walking
// /proc. A pid that vanishes mid-walk is skipped.
func groupRSS(pgid int) (int64, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		pg, pages, ok := parseStat(string(b))
		if ok && pg == pgid {
			total += pages * int64(os.Getpagesize())
		}
	}
	return total, nil
}

// parseStat reads the pgrp and rss (in pages) fields of a /proc/<pid>/stat
// line. The comm field may hold spaces and parentheses, so fields are counted
// after the last ')'.
func parseStat(line string) (pgrp int, rssPages int64, ok bool) {
	i := strings.LastIndexByte(line, ')')
	if i < 0 {
		return 0, 0, false
	}
	// after ')': state ppid pgrp session tty_nr tpgid flags minflt cminflt
	// majflt cmajflt utime stime cutime cstime priority nice num_threads
	// itrealvalue starttime vsize rss
	f := strings.Fields(line[i+1:])
	if len(f) < 22 {
		return 0, 0, false
	}
	pg, err1 := strconv.Atoi(f[2])
	rss, err2 := strconv.ParseInt(f[21], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return pg, rss, true
}

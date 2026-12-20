package supervise

import (
	"path/filepath"
	"strings"
)

// scopePrefix starts the name of every scope wrap creates.
const scopePrefix = "berimbau-run-"

// scopeBase is the part of a scope's unit name that names the run or job directory dir.
func scopeBase(dir string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, filepath.Base(dir))
}

// InScopeOf reports whether cgroup, the text of /proc/<pid>/cgroup, is inside the scope
// of a run whose directory is dir.
func InScopeOf(cgroup, dir string) bool {
	want := scopePrefix + scopeBase(dir) + "-"
	for _, part := range strings.FieldsFunc(cgroup, func(r rune) bool { return r == '/' || r == '\n' }) {
		rest, ok := strings.CutPrefix(part, want)
		// Eight hex digits and no more, so one directory's name is never another's prefix.
		if ok && len(rest) == len("01234567.scope") && strings.HasSuffix(rest, ".scope") {
			return true
		}
	}
	return false
}

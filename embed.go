// Package berimbau holds the files of this repository's own board that `berimbau init
// --auto-merge` writes into a project, so that there is one copy of each.
package berimbau

import (
	_ "embed"
	"errors"
	"strings"
)

//go:embed .berimbau/agents/merger
var merger string

// MergedCheck is the merged check: the current branch's pull request is merged.
//
//go:embed .berimbau/checks/merged
var MergedCheck []byte

// Merger is the merger agent with its two settings: the base branch, and the path of the
// door script from the root of the repository.
func Merger(base, door string) ([]byte, error) {
	lines := strings.Split(merger, "\n")
	for _, s := range []struct{ name, value string }{{"base=", base}, {"door=", door}} {
		found := 0
		for i, l := range lines {
			if strings.HasPrefix(l, s.name) {
				lines[i] = s.name + "'" + strings.ReplaceAll(s.value, "'", `'\''`) + "'"
				found++
			}
		}
		if found != 1 {
			return nil, errors.New("the embedded merger needs exactly one line " + s.name)
		}
	}
	return []byte(strings.Join(lines, "\n")), nil
}

package cli

import (
	"slices"
	"strings"
)

// surfaceOrder is the order Surface lists commands in, the one cli.txt of testdata/compat has
// always had; a command it does not name follows, alphabetically.
var surfaceOrder = strings.Fields("init add take ok back assign move steer stop cancel status inbox card report " +
	"stats lessons flow graph tick update version upgrade uninstall serve service boards help")

// ownJSON is the commands that read their own arguments and take --json.
var ownJSON = map[string]bool{"tick": true, "stats": true, "lessons": true, "flow": true, "graph": true,
	"version": true, "upgrade": true, "boards": true}

// Surface is the command line this build takes, one command, subcommand or flag per line, in
// the format of testdata/compat/v<X.Y.Z>/cli.txt. scripts/freeze-release writes that file
// from it.
func Surface() []string {
	names := map[string]command{}
	for n, c := range commands {
		names[n] = c
	}
	for n, c := range ownSpecs {
		names[n] = c
	}
	names["help"] = command{}
	order := slices.Clone(surfaceOrder)
	var extra []string
	for n := range names {
		if !slices.Contains(order, n) {
			extra = append(extra, n)
		}
	}
	slices.Sort(extra)
	order = append(order, extra...)

	var lines []string
	for _, n := range order {
		c, ok := names[n]
		if !ok {
			continue
		}
		_, own := ownSpecs[n]
		own = own || n == "help"
		lines = append(lines, n)
		for _, f := range strings.Fields(c.flags) {
			if f == "interactive" {
				lines = append(lines, n+" -i")
			}
			lines = append(lines, n+" --"+f)
		}
		if !own || ownJSON[n] {
			lines = append(lines, n+" --json")
		}
		switch n {
		case "service":
			for _, a := range []string{"install", "uninstall", "status"} {
				lines = append(lines, "service "+a)
				if a == "status" {
					lines = append(lines, "service status --json")
				}
			}
		case "boards":
			for _, a := range sortedKeys(boardsActions) {
				lines = append(lines, "boards "+a, "boards "+a+" --json")
			}
			lines = append(lines, "boards scan", "boards scan --json", "boards scan -i")
			for _, f := range strings.Fields(scanSpec.flags) {
				lines = append(lines, "boards scan --"+f)
			}
		case "help":
			lines = append(lines, "help search", "help search --all", "help search --json")
		}
	}
	return lines
}

func sortedKeys[V any](m map[string]V) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

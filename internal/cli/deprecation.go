package cli

import (
	"fmt"
	"strings"
)

// deprecation is a v0.2.0-or-later name on its way out: "cmd", "cmd sub" or "cmd --flag".
// While removedIn is "", the old name runs the replacement with a notice. The commit that
// removes the name sets removedIn; from then on it does not run, and the error names the
// replacement. removedIn only words that error: it is never compared with engine.Version.
type deprecation struct{ name, replacement, deprecatedIn, removedIn string }

// deprecations is the only way a command, subcommand or flag is renamed: a board and its
// scripts written for v0.2.0 go on working (TestCompatSurfaceParses).
var deprecations = []deprecation{}

// isFlag reports whether the row renames a flag of one command.
func (d deprecation) isFlag() bool {
	f := strings.Fields(d.name)
	return len(f) == 2 && strings.HasPrefix(f[1], "-")
}

// use is the row's effect on a match: the notice of a rename, or the error of a removal.
func (d deprecation) use() (notice string, err error) {
	if d.removedIn != "" {
		return "", fmt.Errorf("%q was removed in %s: use %q", d.name, d.removedIn, "berimbau "+d.replacement)
	}
	return fmt.Sprintf("%q is deprecated since %s: use %q", d.name, d.deprecatedIn, "berimbau "+d.replacement), nil
}

// redirect rewrites the deprecated names in args, a command and what follows it, by table:
// first the command or its subcommand, then the flags of the command that results. notice
// has one line per row used. Nothing after "--" is rewritten.
func redirect(table []deprecation, args []string) (out []string, notice string, err error) {
	out = args
	var notices []string
	say := func(d deprecation) error {
		n, err := d.use()
		if err == nil {
			notices = append(notices, n)
		}
		return err
	}
	// The longest name first, so "cmd sub" wins over "cmd".
	for words := 2; words > 0; words-- {
		var match *deprecation
		for i, d := range table {
			f := strings.Fields(d.name)
			if !d.isFlag() && len(f) == words && len(out) >= words && strings.Join(out[:words], " ") == d.name {
				match = &table[i]
			}
		}
		if match == nil {
			continue
		}
		if err := say(*match); err != nil {
			return nil, "", err
		}
		out = append(strings.Fields(match.replacement), out[words:]...)
		break
	}
	for _, d := range table {
		if !d.isFlag() || len(out) == 0 {
			continue
		}
		old, now := strings.Fields(d.name), strings.Fields(d.replacement)
		if out[0] != old[0] {
			continue
		}
		name := strings.TrimLeft(old[1], "-")
		var rewritten []string // a copy of out, made at the first match
		for i := 1; i < len(out) && out[i] != "--"; i++ {
			flagName, value, hasValue := strings.Cut(out[i], "=")
			if flagName != "-"+name && flagName != "--"+name {
				continue
			}
			if rewritten == nil {
				if err := say(d); err != nil {
					return nil, "", err
				}
				rewritten = append([]string(nil), out...)
			}
			rewritten[i] = now[len(now)-1]
			if hasValue {
				rewritten[i] += "=" + value
			}
		}
		if rewritten != nil {
			out = rewritten
		}
	}
	return out, strings.Join(notices, "\n"), nil
}

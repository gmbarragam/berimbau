package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"berimbau/internal/board"
	"berimbau/internal/boards"
	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/lessons"
	"berimbau/internal/stats"
	"berimbau/internal/store"
)

const lessonsUsage = "usage: berimbau lessons [--since <duration>] [--json]"

// sampleWidth is where the text output cuts a group's sample.
const sampleWidth = 120

// boardLessons is what lessons found at one registered path.
type boardLessons struct {
	path    string
	missing bool
	err     error
	groups  []lessons.Group
}

// lessonsCmd reports, for each registered board, the reasons people gave in a window,
// grouped, and which of them a check already catches. It writes no event and takes no lock.
func lessonsCmd(args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("lessons", command{max: 0, flags: "since"}, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau lessons: %v\n%s\n", err, lessonsUsage)
		return exitInvalid
	}
	if !a.sinceSet {
		a.since = defaultSince
	}
	reg, err := boards.LoadDefault()
	if err != nil {
		return exitCode(stderr, "lessons", err)
	}
	if len(reg.Boards) == 0 && !a.json {
		fmt.Fprintln(stdout, "no boards registered (berimbau init registers one)")
		return exitOK
	}
	ctx := context.Background()
	w := stats.Since(time.Now(), a.since)
	var reads []boardLessons
	code := exitOK
	for _, b := range reg.Boards {
		r := readLessons(ctx, b, w)
		switch {
		case r.err == nil:
		case errors.Is(r.err, store.ErrUnavailable):
			code = exitUnavailable
		case code == exitOK:
			code = exitInvalid
		}
		reads = append(reads, r)
	}
	if err := renderLessons(stdout, reads, w, a.since, a.json); err != nil {
		return exitCode(stderr, "lessons", err)
	}
	return code
}

func readLessons(ctx context.Context, b boards.Board, w stats.Window) boardLessons {
	r := boardLessons{path: b.Path}
	if !hasBoard(b.Path) {
		r.missing = true
		return r
	}
	names, err := checkNames(b.Path)
	if err != nil {
		r.err = err
		return r
	}
	_, pages, err := openStore(b.Path, b.Config, false)
	if err != nil {
		r.err = err
		return r
	}
	hs, err := (&eventlog.Log{Pages: pages}).LoadAll(ctx)
	if err != nil {
		r.err = err
		return r
	}
	r.groups = lessons.Cluster(lessons.Collect(hs, w))
	lessons.Mark(r.groups, lessons.Failures(hs, names))
	return r
}

// checkNames lists the checks of the board at root: each .berimbau/checks/<name> or
// <name>.md that the board resolves as a check. A <name>.md resolves only with the
// runner of board.toml, so a board.toml that does not load is an error: listing fewer
// checks would report "no check" for reasons a check does catch.
func checkNames(root string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(root, ".berimbau", "checks"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := board.Load(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		name := strings.TrimSuffix(e.Name(), ".md")
		if _, err := b.Check(name); err == nil && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// nextCheck is a group that repeats and no check catches: the next check to write.
func nextCheck(g lessons.Group) bool { return g.Count >= 2 && !g.Caught() }

func renderLessons(w io.Writer, reads []boardLessons, win stats.Window, since time.Duration, asJSON bool) error {
	if asJSON {
		list := []any{}
		for _, r := range reads {
			item := map[string]any{"path": r.path}
			switch {
			case r.missing:
				item["missing"] = true
			case r.err != nil:
				item["error"] = r.err.Error()
			default:
				gs := []map[string]any{}
				for _, g := range r.groups {
					checks := g.Checks
					if checks == nil {
						checks = []string{}
					}
					kinds := map[event.Kind]int{}
					for k, n := range g.Kinds {
						kinds[k] = n
					}
					gs = append(gs, map[string]any{"count": g.Count, "first": g.First, "last": g.Last,
						"sample": g.Sample, "checks": checks, "caught": g.Caught(), "kinds": kinds})
				}
				item["groups"] = gs
			}
			list = append(list, item)
		}
		return render(w, map[string]any{
			"since": since.String(), "from": win.From.UTC().Format(time.RFC3339), "to": win.To.UTC().Format(time.RFC3339),
			"boards": list,
		}, true)
	}
	if len(reads) == 0 {
		_, err := fmt.Fprintln(w, "no boards registered (berimbau init registers one)")
		return err
	}
	var b strings.Builder
	for _, r := range reads {
		switch {
		case r.missing:
			fmt.Fprintf(&b, "%s: missing (no .berimbau/ there)\n", r.path)
			continue
		case r.err != nil:
			fmt.Fprintf(&b, "%s: error: %v\n", r.path, r.err)
			continue
		}
		fmt.Fprintf(&b, "%s\nwindow: %s .. %s (%s)\n", r.path,
			win.From.UTC().Format(time.RFC3339), win.To.UTC().Format(time.RFC3339), since)
		gs := slices.Clone(r.groups)
		sort.SliceStable(gs, func(i, j int) bool {
			if gs[i].Count != gs[j].Count {
				return gs[i].Count > gs[j].Count
			}
			return nextCheck(gs[i]) && !nextCheck(gs[j])
		})
		for _, g := range gs {
			caught := "no check"
			if g.Caught() {
				caught = "caught by " + strings.Join(g.Checks, ",")
			}
			line := fmt.Sprintf("%d x  first %s last %s  %s", g.Count, short8(g.First), short8(g.Last), caught)
			if nextCheck(g) {
				line += "  next check"
			}
			fmt.Fprintf(&b, "%s\n  %s\n", line, sample(g.Sample))
		}
		if len(gs) == 0 {
			b.WriteString("no repeated reasons\n")
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func short8(id string) string { return id[:min(8, len(id))] }

// sample is the first non-empty line of s, cut at sampleWidth characters.
func sample(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if r := []rune(l); len(r) > sampleWidth {
				return string(r[:sampleWidth])
			}
			return l
		}
	}
	return ""
}

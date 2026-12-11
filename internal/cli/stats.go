package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/boards"
	"berimbau/internal/eventlog"
	"berimbau/internal/stats"
	"berimbau/internal/store"
)

const statsUsage = "usage: berimbau stats [--since <duration>] [--json]"

// defaultSince is the window of stats without --since.
const defaultSince = 7 * 24 * time.Hour

// parseSince is time.ParseDuration that also takes whole days: 7d. It must be above 0.
func parseSince(v string) (time.Duration, error) {
	var d time.Duration
	if n, ok := strings.CutSuffix(v, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil {
			return 0, fmt.Errorf("--since %q: not a duration (72h, 7d)", v)
		}
		d = time.Duration(days) * 24 * time.Hour
	} else {
		var err error
		if d, err = time.ParseDuration(v); err != nil {
			return 0, fmt.Errorf("--since %q: not a duration (72h, 7d)", v)
		}
	}
	if d <= 0 {
		return 0, fmt.Errorf("--since %q: must be above 0", v)
	}
	return d, nil
}

// boardStats is what stats found at one registered path.
type boardStats struct {
	path    string
	missing bool
	err     error
	counts  stats.Counts
	merges  int
	reverts []stats.Revert
	// revertsWhy is why the git history could not say; the other counts stand.
	revertsWhy string
}

// statsCmd reports each registered board's counts in a window. It writes no event, takes
// no lock and never runs gh.
func statsCmd(args []string, stdout, stderr io.Writer, newRepo NewRepo) int {
	a, err := parse("stats", command{max: 0, flags: "since"}, args)
	if err != nil {
		fmt.Fprintf(stderr, "berimbau stats: %v\n%s\n", err, statsUsage)
		return exitInvalid
	}
	if !a.sinceSet {
		a.since = defaultSince
	}
	reg, err := boards.LoadDefault()
	if err != nil {
		return exitCode(stderr, "stats", err)
	}
	if len(reg.Boards) == 0 && !a.json {
		fmt.Fprintln(stdout, "no boards registered (berimbau init registers one)")
		return exitOK
	}
	ctx := context.Background()
	w := stats.Since(time.Now(), a.since)
	var reads []boardStats
	code := exitOK
	for _, b := range reg.Boards {
		r := readStats(ctx, b, w)
		switch {
		case r.err == nil:
		case errors.Is(r.err, store.ErrUnavailable):
			code = exitUnavailable
		case code == exitOK:
			code = exitInvalid
		}
		reads = append(reads, r)
	}
	if err := renderStats(stdout, reads, w, a.since, a.json); err != nil {
		return exitCode(stderr, "stats", err)
	}
	return code
}

func readStats(ctx context.Context, b boards.Board, w stats.Window) boardStats {
	r := boardStats{path: b.Path}
	if !hasBoard(b.Path) {
		r.missing = true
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
	r.counts = stats.Count(hs, w)
	var gitErr error
	r.merges, r.reverts, gitErr = stats.Reverts(ctx, b.Path, w)
	if gitErr != nil {
		r.revertsWhy = gitErr.Error()
	}
	return r
}

func renderStats(w io.Writer, reads []boardStats, win stats.Window, since time.Duration, asJSON bool) error {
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
				c := r.counts
				item["created"], item["done"], item["cancelled"] = c.Created, c.Done, c.Cancelled
				item["runs"], item["cards_with_runs"], item["max_runs_per_card"] = c.Runs, c.CardsWithRuns(), c.MaxRunsPerCard()
				item["rejections"], item["moves"], item["stops"] = c.Rejections, c.Moves, c.Stops
				item["attempts_exhausted"], item["auto_merges"] = c.AttemptsExhausted, r.merges
				rs := []map[string]string{}
				for _, v := range r.reverts {
					rs = append(rs, map[string]string{"commit": v.Commit, "of": v.Of, "pr": v.PR})
				}
				item["reverts"] = rs
				if r.revertsWhy != "" {
					item["reverts_error"] = r.revertsWhy
				}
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
		c := r.counts
		fmt.Fprintf(&b, "%s\nwindow: %s .. %s (%s)\n", r.path,
			win.From.UTC().Format(time.RFC3339), win.To.UTC().Format(time.RFC3339), since)
		fmt.Fprintf(&b, "created: %d\ndone: %d\ncancelled: %d\n", c.Created, c.Done, c.Cancelled)
		mean := 0.0
		if n := c.CardsWithRuns(); n > 0 {
			mean = float64(c.Runs) / float64(n)
		}
		fmt.Fprintf(&b, "runs: %d over %d cards (mean %.1f, max %d)\n", c.Runs, c.CardsWithRuns(), mean, c.MaxRunsPerCard())
		fmt.Fprintf(&b, "rejections: %d\nmoves: %d\nstops: %d\nattempts exhausted: %d\n",
			c.Rejections, c.Moves, c.Stops, c.AttemptsExhausted)
		if r.revertsWhy != "" {
			fmt.Fprintf(&b, "reverts: unknown (%s)\n", r.revertsWhy)
			continue
		}
		fmt.Fprintf(&b, "reverts of auto-merges: %d of %d auto-merges\n", len(r.reverts), r.merges)
		for _, v := range r.reverts {
			fmt.Fprintf(&b, "  %s reverts %s (%s) %s\n", short(v.Commit), v.PR, short(v.Of), v.Date.UTC().Format("2006-01-02"))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func short(sha string) string { return sha[:min(7, len(sha))] }

package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"berimbau/internal/contract"
)

// maxPlanFiles is the most files the Changes section of a plan may name. Measured on
// 2026-12-14 with the PLAN SIZE section of run-times -runs on this repository's board:
//
//	card (PR)        files  build timeouts (limits)   build tokens  lines added
//	01m9t866 (#95)      22  1 (30m,30m,30m)               12006648         1322
//	01m9t70c (#87)      17  2 (20m,20m,30m,30m)            8989358         1090
//	01m9t7yt (#89)      15  0 (30m)                        3010433          278
//	01m9tcp9 (#92)      13  0 (30m)                        1998213          626
//	01m9tanz (#91)      12  0 (30m)                        4936222         1052
//	01m9tbr7 (#94)      11  0 (30m)                        3606144          478
//
// The limit refuses #95 and #87 and passes #94 with one file to spare. The evidence for
// it is weak: over all built cards, 14 of 81 at or under 12 files had a build timeout and
// 6 of 35 over it, the same 17%; a 4-file plan timed out and a 57-file one did not. Most
// of those builds had 20m, not 30m. Measure again before trusting the number.
const maxPlanFiles = 12

// planSize is what a plan says it changes, read from its Changes section.
type planSize struct {
	files, packages []string
	changes         bool // the section was found
}

var (
	backticked = regexp.MustCompile("`([^`]*)`")
	lineSuffix = regexp.MustCompile(`(:\d+(-\d+)?)+$`)
)

// readPlan counts the names in the text from "## Changes" to the next "## " heading,
// leaving out fenced code blocks.
func readPlan(text string) planSize {
	var (
		p      planSize
		names  []string
		fence  string
		inside bool
		add    = func(s string) { names = append(names, fileName(s)) }
	)
	for _, l := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(l, " \t")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if strings.HasPrefix(l, "## ") {
			inside = strings.TrimSpace(l) == "## Changes"
			p.changes = p.changes || inside
			continue
		}
		if !inside {
			continue
		}
		for _, m := range backticked.FindAllStringSubmatch(l, -1) {
			add(m[1])
		}
		if strings.HasPrefix(l, "###") {
			// The spans are counted above, and a span with a space is not a name.
			for _, w := range strings.Fields(backticked.ReplaceAllString(strings.TrimLeft(l, "#"), " ")) {
				add(strings.TrimSuffix(strings.Trim(w, "(),;:"), "."))
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, n := range names {
		bare := !strings.Contains(n, "/")
		if n == "" || bare && slices.ContainsFunc(names, func(o string) bool { return strings.HasSuffix(o, "/"+n) }) {
			continue
		}
		p.files = append(p.files, n)
		if pkg := packageOf(n); pkg != "" {
			p.packages = append(p.packages, pkg)
		}
	}
	slices.Sort(p.packages)
	p.packages = slices.Compact(p.packages)
	return p
}

// fileName is s without a line number when it names a file or a directory, else "".
func fileName(s string) string {
	if strings.ContainsAny(s, " \t<$=(*") || strings.Contains(s, "://") || strings.Contains(s, "...") || strings.HasPrefix(s, "origin/") {
		return ""
	}
	s = lineSuffix.ReplaceAllString(s, "")
	if strings.Contains(s, "/") || slices.ContainsFunc([]string{".go", ".md", ".txt", ".toml", ".json", ".sh"},
		func(ext string) bool { return strings.HasSuffix(s, ext) }) {
		return s
	}
	return ""
}

// packageOf is the first two path segments under internal/, scripts/ or cmd/, else the
// first segment; a bare file name has none.
func packageOf(name string) string {
	name = strings.Trim(name, "/")
	first, rest, ok := strings.Cut(name, "/")
	if !ok {
		return ""
	}
	if first == "internal" || first == "scripts" || first == "cmd" {
		second, _, _ := strings.Cut(rest, "/")
		return first + "/" + second
	}
	return first
}

// checkPlan is the -plan mode: 0 when the plan in file names at most maxPlanFiles.
func checkPlan(file string, stdout, stderr io.Writer) int {
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "run-times:", err)
		return 1
	}
	p := readPlan(string(data))
	if !p.changes {
		fmt.Fprintf(stdout, "plan refused: %s has no \"## Changes\" section, so the files it names cannot be counted\n", file)
		return 1
	}
	fmt.Fprintf(stdout, "files %d (limit %d): %s\npackages %d: %s\n", len(p.files), maxPlanFiles,
		strings.Join(p.files, ", "), len(p.packages), strings.Join(p.packages, ", "))
	if len(p.files) <= maxPlanFiles {
		return 0
	}
	fmt.Fprintf(stdout, "plan refused: it names %d files, over the limit of %d, too large to build before the timeout.\n"+
		"Split the request into cards that each end in a verified state, in order, each naming at most %d files. "+
		"End with `BERIMBAU: needs_human: split:` followed by the cards in order, one line of scope and proof each. "+
		"Do not drop scope or hide names to fit.\n", len(p.files), maxPlanFiles, maxPlanFiles)
	return 1
}

// cardSize is one row of PLAN SIZE: what a card's plan named and what building it took.
type cardSize struct {
	card             string
	planSize         planSize
	builds, timeouts int
	limit            []string // each build's time limit, in run order
	weak             bool     // a timeout under 20m, weaker evidence
	tokens           string
	linesAdded, pr   string
}

// planSizes is a row for every card with a plan: the task.md of its last plan run before
// its first build run. The notes say what could not be read. repo, when not empty, is
// where the cards' merge commits are.
func (b *board) planSizes(repo string) (rows []cardSize, notes []string) {
	cards := map[string][]agentRun{}
	for _, r := range b.runs {
		cards[r.card] = append(cards[r.card], r)
	}
	var merged map[string]merge
	if repo != "" {
		var err error
		if merged, err = merges(repo); err != nil {
			notes = append(notes, "no lines added: "+err.Error())
		}
	}
	for _, card := range sortedKeys(cards) {
		runs := cards[card]
		slices.SortFunc(runs, func(x, y agentRun) int { return cmp.Compare(x.id, y.id) }) // ids are in time order
		row := cardSize{card: card, linesAdded: "-", pr: "-"}
		var plan []byte
		var tokens int64
		counted, missing := 0, 0
		for _, r := range runs {
			dir := filepath.Join(b.dir, card, r.id)
			switch r.step {
			case "plan":
				if data, err := os.ReadFile(filepath.Join(dir, "task.md")); err == nil && row.builds == 0 {
					plan = data
				}
			case "build":
				row.builds++
				limit := "?"
				if r.limit > 0 {
					limit = shortDuration(r.limit)
				}
				row.limit = append(row.limit, limit)
				if r.timedOut {
					row.timeouts++
					row.weak = row.weak || r.limit > 0 && r.limit < 20*time.Minute
				}
				if n, ok := runTokens(dir); ok {
					tokens, counted = tokens+n, counted+1
				} else {
					missing++
					notes = append(notes, card+"/"+r.id+": no readable usage in meta.json")
				}
			}
		}
		if plan == nil {
			continue
		}
		row.planSize = readPlan(string(plan))
		if !row.planSize.changes {
			notes = append(notes, card+": its plan has no \"## Changes\" section, left out of the summary")
		}
		row.tokens = "-"
		if counted > 0 {
			row.tokens = strconv.FormatInt(tokens, 10)
			if missing > 0 {
				row.tokens += "+" // a lower bound
			}
		}
		if m, ok := merged[card]; ok {
			row.pr = m.pr
			if n, err := linesAdded(repo, m.commit); err != nil {
				notes = append(notes, card+": "+err.Error())
			} else {
				row.linesAdded = strconv.Itoa(n)
			}
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(x, y cardSize) int { return cmp.Compare(len(x.planSize.files), len(y.planSize.files)) })
	return rows, notes
}

// runTokens is the input, output and cache tokens of the run in dir: its models rows,
// else its usage total, as berimbau report counts them.
func runTokens(dir string) (int64, bool) {
	meta, err := contract.ReadMeta(dir)
	if err != nil {
		return 0, false
	}
	rows := meta.Models
	if len(rows) == 0 && meta.Usage != nil {
		rows = append(rows, *meta.Usage)
	}
	var n int64
	for _, u := range rows {
		n += u.TokensIn + u.TokensOut + u.CacheRead + u.CacheWrite
	}
	return n, len(rows) > 0
}

func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

type merge struct{ commit, pr string }

var prNumber = regexp.MustCompile(`#\d+`)

func git(repo string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// merges is each card's newest merge commit: the one whose subject ends card/<card id>.
func merges(repo string) (map[string]merge, error) {
	out, err := git(repo, "log", "--merges", "--format=%H %s")
	if err != nil {
		return nil, err
	}
	m := map[string]merge{}
	for _, l := range strings.Split(out, "\n") {
		commit, subject, _ := strings.Cut(l, " ")
		i := strings.LastIndex(subject, "card/")
		if i < 0 || len(subject)-i != len("card/")+26 {
			continue
		}
		if card := subject[i+len("card/"):]; m[card].commit == "" {
			m[card] = merge{commit: commit, pr: cmp.Or(prNumber.FindString(subject), "-")}
		}
	}
	return m, nil
}

// linesAdded is the lines the merge commit brought in; a binary file counts 0.
func linesAdded(repo, commit string) (int, error) {
	out, err := git(repo, "diff", "--numstat", commit+"^1..."+commit+"^2")
	if err != nil {
		return 0, err
	}
	total := 0
	for _, l := range strings.Split(out, "\n") {
		added, _, _ := strings.Cut(l, "\t")
		n, _ := strconv.Atoi(added) // "-" for a binary file
		total += n
	}
	return total, nil
}

// reportPlanSize writes the PLAN SIZE section and returns its notes.
func (b *board) reportPlanSize(w io.Writer, repo string) []string {
	rows, notes := b.planSizes(repo)
	fmt.Fprintln(w, "\nPLAN SIZE (files and packages the plan's Changes section names; tokens: input, output and cache of the build runs, + when some left none)")
	fmt.Fprintf(w, "%-26s %5s %8s %6s %-30s %10s %5s %6s\n", "card", "files", "packages", "builds", "timeouts (each build's limit)", "tokens", "PR", "added")
	// under and over count the built cards, and those of them with a build timeout.
	var under, underOut, over, overOut int
	smallestOut, largestIn := -1, -1
	for _, r := range rows {
		files, packages := "-", "-"
		if r.planSize.changes {
			files, packages = strconv.Itoa(len(r.planSize.files)), strconv.Itoa(len(r.planSize.packages))
		}
		timeouts := strconv.Itoa(r.timeouts)
		if len(r.limit) > 0 {
			timeouts += " (" + strings.Join(r.limit, ",") + ")"
		}
		if r.weak {
			timeouts += " under 20m: weaker"
		}
		fmt.Fprintf(w, "%-26s %5s %8s %6d %-30s %10s %5s %6s\n", r.card, files, packages, r.builds, timeouts, r.tokens, r.pr, r.linesAdded)
		if !r.planSize.changes || r.builds == 0 {
			continue
		}
		n, out := len(r.planSize.files), min(r.timeouts, 1)
		if n <= maxPlanFiles {
			under, underOut = under+1, underOut+out
		} else {
			over, overOut = over+1, overOut+out
		}
		if out == 0 {
			largestIn = max(largestIn, n)
		} else if smallestOut < 0 || n < smallestOut {
			smallestOut = n
		}
	}
	number := func(n int) string {
		if n < 0 {
			return "none"
		}
		return strconv.Itoa(n)
	}
	fmt.Fprintf(w, "limit %d files. Built cards with a build timeout: %d of %d at or under it, %d of %d over it\n",
		maxPlanFiles, underOut, under, overOut, over)
	fmt.Fprintf(w, "smallest plan with a timeout: %s files; largest plan without one: %s files\n", number(smallestOut), number(largestIn))
	return notes
}

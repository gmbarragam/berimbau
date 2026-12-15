// Command run-times says where the time of a board's agent runs went, from the files the
// runs left: exit.json, spec.json and the Claude runner's stream.jsonl. It only reads.
//
//	go run ./scripts/run-times -runs <project>/.berimbau/runs [-repo <dir>]
//	go run ./scripts/run-times -plan <file>
//
// The first form ends with PLAN SIZE: per card, the files and packages its plan's Changes
// section names beside its build runs, build timeouts and tokens (from task.md, spec.json,
// exit.json and meta.json), and with -repo the PR and lines added by its merge commit.
//
// The second is a board check on a plan step: it exits 1 when the plan in file names more
// than maxPlanFiles files in its "## Changes" section, or has none.
package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("run-times", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("runs", "", "the board's runs directory")
	edits := f.String("execution", "build,review", "the steps whose runs change code, for the calls per run")
	repo := f.String("repo", "", "the board's repository, for the lines each card added")
	plan := f.String("plan", "", "a plan to check against the file limit, instead of a report")
	if err := f.Parse(args); err != nil {
		return 2
	}
	if (*dir == "") == (*plan == "") || *plan != "" && *repo != "" || f.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: run-times -runs <dir> [-execution step,step] [-repo <dir>] | run-times -plan <file>")
		return 2
	}
	if *plan != "" {
		return checkPlan(*plan, stdout, stderr)
	}
	b, err := load(*dir)
	if err != nil {
		fmt.Fprintln(stderr, "run-times:", err)
		return 1
	}
	b.report(stdout, strings.Split(*edits, ","), *repo)
	return 0
}

// agentRun is one run directory. Times inside it are milliseconds from its first stream
// line; start and end are the monotonic clock of boot.
type agentRun struct {
	card, id, step, day, boot string
	timedOut                  bool
	ms                        int64
	start, end                int64 // nanoseconds
	calls                     []call
	limit                     time.Duration // spec.json's timeout, 0 when unknown
}

type call struct {
	label    string
	from, to int64
	suite    bool
	cut      bool // no end seen: it ran until the run ended
}

type board struct {
	dir            string
	runs           []agentRun
	skipped, notes []string
}

// load reads <dir>/<card>/<run>. Cards and runs are named by 26-character ids; anything
// else there (the cache, feedback, check jobs) is not a run.
func load(dir string) (board, error) {
	b := board{dir: dir}
	cards, err := os.ReadDir(dir)
	if err != nil {
		return b, err
	}
	for _, c := range cards {
		if !c.IsDir() || len(c.Name()) != 26 {
			continue
		}
		runs, err := os.ReadDir(filepath.Join(dir, c.Name()))
		if err != nil {
			return b, err
		}
		for _, r := range runs {
			if !r.IsDir() || len(r.Name()) != 26 {
				continue
			}
			b.read(filepath.Join(dir, c.Name(), r.Name()), c.Name(), r.Name())
		}
	}
	return b, nil
}

func (b *board) read(dir, card, id string) {
	name := card + "/" + id
	var exit struct {
		TimedOut bool   `json:"timed_out"`
		Stopped  bool   `json:"stopped"`
		Ms       *int64 `json:"duration_ms"`
		EndedAt  string `json:"ended_at"`
		Mono     struct {
			Boot  string `json:"boot"`
			Nanos int64  `json:"nanos"`
		} `json:"ended_mono"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "exit.json"))
	if errors.Is(err, fs.ErrNotExist) {
		b.skipped = append(b.skipped, name+": no exit.json (still running, or lost)")
		return
	}
	if err == nil {
		err = json.Unmarshal(data, &exit)
	}
	if err != nil || exit.Ms == nil || len(exit.EndedAt) < 10 {
		b.skipped = append(b.skipped, name+": torn or incomplete exit.json")
		return
	}
	var spec struct {
		Env       []string `json:"env"`
		TimeoutNs int64    `json:"timeout_ns"`
	}
	step := "?"
	if data, err := os.ReadFile(filepath.Join(dir, "spec.json")); err != nil || json.Unmarshal(data, &spec) != nil {
		b.notes = append(b.notes, name+": no readable spec.json, step unknown")
	}
	for _, e := range spec.Env {
		if v, ok := strings.CutPrefix(e, "BERIMBAU_STEP="); ok {
			step = v
		}
	}
	// A stop after the time limit is a timeout too, as the engine counts it.
	late := exit.Stopped && spec.TimeoutNs > 0 && *exit.Ms >= spec.TimeoutNs/1e6
	r := agentRun{card: card, id: id, step: step, day: exit.EndedAt[:10], boot: exit.Mono.Boot, timedOut: exit.TimedOut || late,
		ms: *exit.Ms, start: exit.Mono.Nanos - *exit.Ms*1e6, end: exit.Mono.Nanos, limit: time.Duration(spec.TimeoutNs)}
	stream, err := os.Open(filepath.Join(dir, "stream.jsonl"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// A script agent writes none, so only a timed-out run is worth naming.
		if r.timedOut {
			b.notes = append(b.notes, name+": no stream.jsonl, its time is not split")
		}
	case err != nil:
		b.notes = append(b.notes, name+": "+err.Error())
	default:
		defer stream.Close()
		var bad []int
		if r.calls, bad, err = calls(stream, r.ms); err != nil {
			b.notes = append(b.notes, name+": stream.jsonl: "+err.Error())
		}
		if len(bad) > 0 {
			b.notes = append(b.notes, fmt.Sprintf("%s: stream.jsonl has torn lines %v, ignored", name, bad))
		}
	}
	b.runs = append(b.runs, r)
}

type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Timestamp string `json:"timestamp"`  // assistant and user lines
	WrittenAt string `json:"written_at"` // the rest, from newer runners
	TaskID    string `json:"task_id"`
	ToolUseID string `json:"tool_use_id"`
	Status    string `json:"status"`
	Ms        int64  `json:"duration_ms"`
	Patch     struct {
		Backgrounded bool   `json:"is_backgrounded"`
		Status       string `json:"status"`
	} `json:"patch"`
	Backgrounded bool            `json:"is_backgrounded"`
	Message      json.RawMessage `json:"message"` // a string in some system lines
}

type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	Input     struct {
		Command      string `json:"command"`
		FilePath     string `json:"file_path"`
		Pattern      string `json:"pattern"`
		InBackground bool   `json:"run_in_background"`
	} `json:"input"`
}

// calls is the tool calls of a run that lasted runMs, and the numbers of the lines it
// could not read. A call runs from its tool_use to its tool_result; a command moved to
// the background runs until its task ends.
func calls(stream io.Reader, runMs int64) ([]call, []int, error) {
	type state struct {
		call
		background, done, denied bool
		task                     string
	}
	var (
		first time.Time
		order []string
		byID  = map[string]*state{}
		tasks = map[string]*state{}
		bad   []int
		in    = bufio.NewReader(stream)
	)
	at := func(stamp string) (int64, bool) {
		t, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return 0, false
		}
		if first.IsZero() {
			first = t
		}
		return max(0, min(t.Sub(first).Milliseconds(), runMs)), true
	}
	for n := 1; ; n++ {
		data, err := in.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, bad, err
		}
		var l line
		if len(data) > 0 && json.Unmarshal(data, &l) != nil {
			bad = append(bad, n)
			l = line{}
		}
		now, timed := at(cmp.Or(l.Timestamp, l.WrittenAt))
		var message struct {
			Content []block `json:"content"`
		}
		_ = json.Unmarshal(l.Message, &message) // a plain string has no tool blocks
		for _, k := range message.Content {
			switch {
			case k.Type == "tool_use" && timed:
				what := cmp.Or(k.Input.Command, k.Input.FilePath, k.Input.Pattern)
				byID[k.ID] = &state{call: call{label: k.Name + " " + what, from: now, to: runMs,
					suite: k.Name == "Bash" && suiteCommand(k.Input.Command)}, background: k.Input.InBackground}
				order = append(order, k.ID)
			case k.Type == "tool_result":
				if s := byID[k.ToolUseID]; s != nil && timed {
					s.denied = strings.Contains(string(k.Content), "has been denied")
					if !s.background && !s.done {
						s.to, s.done = now, true
					}
				}
			}
		}
		switch l.Subtype {
		case "task_started":
			if s := byID[l.ToolUseID]; s != nil {
				s.task, s.background = l.TaskID, s.background || l.Backgrounded
				tasks[l.TaskID] = s
			}
		case "task_updated", "task_notification":
			s := tasks[l.TaskID]
			if s == nil {
				break
			}
			if l.Patch.Backgrounded {
				// The tool_result that follows only says so: the command goes on.
				s.background, s.done, s.to = true, false, runMs
			}
			if s.background && !s.done && cmp.Or(l.Status, l.Patch.Status) != "" {
				switch {
				case timed:
					s.to, s.done = now, true
				case l.Ms > 0:
					s.to, s.done = min(s.from+l.Ms, runMs), true
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	var out []call
	for _, id := range order {
		s := byID[id]
		if s.denied {
			continue // it never ran
		}
		s.cut = !s.done
		out = append(out, s.call)
	}
	return out, bad, nil
}

// suiteCommand reports whether the shell command runs the whole test suite: make, make
// all, make quick or the tests check, also behind scripts/timed.
func suiteCommand(command string) bool {
	return slices.ContainsFunc(commands(command), suiteArgs)
}

func suiteArgs(a []string) bool {
	for len(a) > 0 {
		switch {
		case strings.Contains(a[0], "=") && !strings.HasPrefix(a[0], "-"), a[0] == "time", a[0] == "nice", a[0] == "env":
			a = a[1:]
		case a[0] == "timeout" && len(a) > 1:
			a = a[2:]
		case len(a) > 2 && a[0] == "go" && a[1] == "run" && path.Clean(a[2]) == "scripts/timed":
			i := slices.Index(a, "--")
			if i < 0 {
				return false
			}
			a = a[i+1:]
		default:
			return suiteProgram(a)
		}
	}
	return false
}

func suiteProgram(a []string) bool {
	const check = ".berimbau/checks/tests"
	switch path.Base(a[0]) {
	case "make":
		for i := 1; i < len(a); i++ {
			switch {
			case a[i] == "-C" || a[i] == "-f":
				i++
			case strings.HasPrefix(a[i], "-"), strings.Contains(a[i], "="), a[i] == "all", a[i] == "quick":
			default:
				if _, err := strconv.Atoi(a[i]); err != nil { // the count of -j
					return false
				}
			}
		}
		return true
	case "sh", "bash":
		for i := 1; i < len(a); i++ {
			switch {
			case a[i] == "-n":
				return false
			case a[i] == "-c":
				return i+1 < len(a) && suiteCommand(a[i+1])
			case !strings.HasPrefix(a[i], "-"):
				return strings.HasSuffix(a[i], check)
			}
		}
		return false
	}
	return strings.HasSuffix(a[0], check)
}

// commands splits a shell command line into the words of each simple command, enough to
// tell what runs from what is only mentioned: quotes, comments, heredocs and
// redirections are followed, expansions are not.
func commands(s string) [][]string {
	var (
		out      [][]string
		words    []string
		word     strings.Builder
		quote    byte
		inWord   bool
		redirect bool     // the next word is a redirection's file
		heredocs []string // delimiters whose bodies start at the next newline
		heredoc  bool     // the next word is a delimiter
	)
	endWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		word.Reset()
		inWord = false
		switch {
		case heredoc:
			heredocs, heredoc = append(heredocs, w), false
		case redirect:
			redirect = false
		default:
			words = append(words, w)
		}
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			out, words = append(out, words), nil
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				if c == '\\' && quote == '"' && i+1 < len(s) {
					i++
				}
				word.WriteByte(s[i])
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '\\' && i+1 < len(s):
			i++
			if s[i] != '\n' {
				word.WriteByte(s[i])
				inWord = true
			}
		case c == ' ' || c == '\t':
			endWord()
		case c == '#' && !inWord:
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case c == '<' && strings.HasPrefix(s[i:], "<<") && !strings.HasPrefix(s[i:], "<<<"):
			endWord()
			i++
			if i+1 < len(s) && s[i+1] == '-' {
				i++
			}
			heredoc = true
		case c == '>' || c == '<':
			if _, err := strconv.Atoi(word.String()); err == nil { // 2>file
				word.Reset()
				inWord = false
			}
			endWord()
			for i+1 < len(s) && (s[i+1] == '>' || s[i+1] == '&' || s[i+1] == '<') {
				i++
			}
			redirect = true
		case c == '\n':
			endCommand()
			for _, end := range heredocs {
				for i+1 < len(s) {
					next, _, _ := strings.Cut(s[i+1:], "\n")
					i = min(i+1+len(next), len(s))
					if strings.TrimSpace(next) == end {
						break
					}
				}
			}
			heredocs = nil
		case c == ';' || c == '&' || c == '|' || c == '(' || c == ')':
			endCommand()
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCommand()
	return out
}

// covered is the time at least one call was running.
func covered(cs []call) int64 {
	sorted := slices.SortedFunc(slices.Values(cs), func(a, b call) int { return cmp.Compare(a.from, b.from) })
	var total, end int64
	for _, c := range sorted {
		if c.to > end {
			total += c.to - max(c.from, end)
			end = c.to
		}
	}
	return total
}

// others counts the other runs alive at some time between from and to, on self's boot.
// It is -1 when self's exit.json has no monotonic clock to place it on.
func (b *board) others(self agentRun, from, to int64) int {
	if self.boot == "" {
		return -1
	}
	n := 0
	for _, r := range b.runs {
		if (r.card != self.card || r.id != self.id) && r.boot == self.boot && r.start < to && from < r.end {
			n++
		}
	}
	return n
}

func (b *board) during(r agentRun, c call) int {
	return b.others(r, r.start+c.from*1e6, r.start+c.to*1e6)
}

func count(n int) string {
	if n < 0 {
		return "unknown"
	}
	return strconv.Itoa(n)
}

// ran reports whether a suite call's time is the suite's: one that ended sooner stopped
// before its tests, at gofmt or vet.
func ran(c call) bool { return !c.cut && c.to-c.from >= 30_000 }

// rank is the nearest-rank percentile p of v, 0 when v is empty.
func rank[T cmp.Ordered](v []T, p int) T {
	var zero T
	if len(v) == 0 {
		return zero
	}
	s := slices.Sorted(slices.Values(v))
	return s[max(0, (p*len(s)+99)/100-1)]
}

func span(ms int64) string { return (time.Duration(ms) * time.Millisecond).Round(time.Second).String() }

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 110 {
		return string(r[:110]) + "..."
	}
	return s
}

func (b *board) report(w io.Writer, execution []string, repo string) {
	slices.SortFunc(b.runs, func(x, y agentRun) int { return cmp.Or(cmp.Compare(x.day, y.day), cmp.Compare(x.id, y.id)) })
	days := map[string][]agentRun{}
	steps := map[string][]agentRun{}
	var timedOut []agentRun
	for _, r := range b.runs {
		days[r.day] = append(days[r.day], r)
		steps[r.step] = append(steps[r.step], r)
		if r.timedOut {
			timedOut = append(timedOut, r)
		}
	}
	unplaced := 0
	for _, r := range b.runs {
		if r.boot == "" {
			unplaced++
		}
	}
	fmt.Fprintf(w, "runs: %d, timed out: %d, skipped: %d\n", len(b.runs), len(timedOut), len(b.skipped))
	fmt.Fprintf(w, "runs with no monotonic end, left out of the counts of other runs alive: %d\n", unplaced)
	fmt.Fprintln(w, "a call's time runs from the request: one queued behind another includes the wait")

	fmt.Fprintln(w, "\nPER DAY (the day a run ended)")
	for _, day := range sortedKeys(days) {
		n := 0
		for _, r := range days[day] {
			if r.timedOut {
				n++
			}
		}
		fmt.Fprintf(w, "%s  runs %d, timed out %d (%.1f%%)\n", day, len(days[day]), n, 100*float64(n)/float64(len(days[day])))
	}

	fmt.Fprintf(w, "\nFULL-SUITE CALLS PER DAY (durations: the calls that ended after 30s or more; execution runs: %s)\n", strings.Join(execution, ", "))
	for _, day := range sortedKeys(days) {
		var durations, alone, crowded []int64
		var perRun, alive []int
		total := 0
		for _, r := range days[day] {
			n := 0
			for _, c := range r.calls {
				if !c.suite {
					continue
				}
				n++
				o := b.during(r, c)
				if o >= 0 {
					alive = append(alive, o)
				}
				if ran(c) {
					durations = append(durations, c.to-c.from)
					switch {
					case o == 0:
						alone = append(alone, c.to-c.from)
					case o > 0:
						crowded = append(crowded, c.to-c.from)
					}
				}
			}
			total += n
			if slices.Contains(execution, r.step) {
				perRun = append(perRun, n)
			}
		}
		mean := 0.0
		if len(perRun) > 0 {
			sum := 0
			for _, n := range perRun {
				sum += n
			}
			mean = float64(sum) / float64(len(perRun))
		}
		others := "unknown"
		if len(alive) > 0 {
			others = strconv.Itoa(rank(alive, 50))
		}
		fmt.Fprintf(w, "%s  calls %d (%d timed), duration median %s max %s; per execution run median %d mean %.1f (%d runs); other runs alive during a call, median %s\n",
			day, total, len(durations), span(rank(durations, 50)), span(rank(durations, 100)), rank(perRun, 50), mean, len(perRun), others)
		fmt.Fprintf(w, "            alone: median %s (%d calls); with other runs alive: median %s (%d calls)\n",
			span(rank(alone, 50)), len(alone), span(rank(crowded, 50)), len(crowded))
	}

	fmt.Fprintln(w, "\nFULL-SUITE DURATION BY OTHER RUNS ALIVE (all days, same calls)")
	byLoad := map[int][]int64{}
	for _, r := range b.runs {
		for _, c := range r.calls {
			if n := b.during(r, c); c.suite && ran(c) && n >= 0 {
				byLoad[min(n, 3)] = append(byLoad[min(n, 3)], c.to-c.from)
			}
		}
	}
	for n := range 4 {
		label := strconv.Itoa(n)
		if n == 3 {
			label = "3+"
		}
		d := byLoad[n]
		fmt.Fprintf(w, "%-2s  calls %d, median %s, 90th %s, max %s\n", label, len(d), span(rank(d, 50)), span(rank(d, 90)), span(rank(d, 100)))
	}

	fmt.Fprintln(w, "\nPER STEP (runs that did not time out)")
	for _, step := range sortedKeys(steps) {
		var d []int64
		for _, r := range steps[step] {
			if !r.timedOut {
				d = append(d, r.ms)
			}
		}
		fmt.Fprintf(w, "%-10s runs %d, median %s, 90th %s, max %s; timed out %d\n",
			step, len(d), span(rank(d, 50)), span(rank(d, 90)), span(rank(d, 100)), len(steps[step])-len(d))
	}

	fmt.Fprintln(w, "\nTIMED-OUT RUNS (tools: time with a command or tool running; model: the rest)")
	var all, inTools, inSuites int64
	var suiteCounts []int
	for _, r := range timedOut {
		suites := slices.DeleteFunc(slices.Clone(r.calls), func(c call) bool { return !c.suite })
		all, inTools, inSuites = all+r.ms, inTools+covered(r.calls), inSuites+covered(suites)
		suiteCounts = append(suiteCounts, len(suites))
	}
	fmt.Fprintf(w, "all %d: %s, tools %s, model %s, in full suites %s; full-suite calls per run, median %d max %d\n",
		len(timedOut), span(all), span(inTools), span(all-inTools), span(inSuites), rank(suiteCounts, 50), rank(suiteCounts, 100))
	for _, r := range timedOut {
		tools := covered(r.calls)
		var suites []string
		var suiteCalls []call
		for _, c := range r.calls {
			if !c.suite {
				continue
			}
			suiteCalls = append(suiteCalls, c)
			s := fmt.Sprintf("%s with %s others", span(c.to-c.from), count(b.during(r, c)))
			if c.cut {
				s += " (cut off)"
			}
			suites = append(suites, s)
		}
		fmt.Fprintf(w, "%s card %s run %s step %s\n", r.day, r.card, r.id, r.step)
		fmt.Fprintf(w, "  duration %s, tools %s, model %s, in full suites %s; other runs alive %s\n",
			span(r.ms), span(tools), span(r.ms-tools), span(covered(suiteCalls)), count(b.others(r, r.start, r.end)))
		fmt.Fprintf(w, "  full-suite calls %d: %s\n", len(suites), strings.Join(suites, ", "))
		longest := slices.SortedStableFunc(slices.Values(r.calls), func(x, y call) int { return cmp.Compare(y.to-y.from, x.to-x.from) })
		for _, c := range longest[:min(5, len(longest))] {
			fmt.Fprintf(w, "  %8s  %s\n", span(c.to-c.from), short(c.label))
		}
	}

	planNotes := b.reportPlanSize(w, repo)

	for _, list := range []struct {
		title string
		lines []string
	}{{"SKIPPED", b.skipped}, {"NOTES", slices.Concat(b.notes, planNotes)}} {
		if len(list.lines) > 0 {
			fmt.Fprintf(w, "\n%s\n", list.title)
			for _, l := range list.lines {
				fmt.Fprintln(w, l)
			}
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

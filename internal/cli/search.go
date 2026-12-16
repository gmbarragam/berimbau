package cli

import (
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
)

// helpPage is one page `berimbau help search` reads; open is the command that prints it.
type helpPage struct{ name, open, text string }

// helpMatch is a page that holds at least one of the words searched for.
type helpMatch struct {
	Page    string   `json:"page"`
	Command string   `json:"command"`
	Words   []string `json:"words"` // the words the page holds, lower case, in query order
	Lines   []string `json:"lines"` // up to maxMatchLines matching lines, in page order
}

const (
	maxMatches    = 5
	maxMatchLines = 3
	searchUsage   = "usage: berimbau help search <words> [--all] [--json]"
	boldOn        = "\x1b[1m"
	boldOff       = "\x1b[0m"
)

// helpPages is every topic, then every command by name. The overview is what lists
// them, so it is no page. The commands come from the embedded cmd-<name>.txt files:
// reading ownCommands, which holds help, would be an initialization cycle.
func helpPages() []helpPage {
	var pages []helpPage
	for _, name := range topics {
		pages = append(pages, helpPage{name, "berimbau help " + name, helpFor(name)})
	}
	files, _ := fs.Glob(helpFiles, "help/cmd-*.txt") // the pattern is well formed
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(strings.TrimPrefix(f, "help/cmd-"), ".txt"))
	}
	slices.Sort(names)
	for _, name := range names {
		open := "berimbau help " + name
		if slices.Contains(topics, name) { // `help <name>` is the topic
			open = "berimbau " + name + " --help"
		}
		pages = append(pages, helpPage{name, open, helpText("cmd-" + name)})
	}
	return pages
}

// queryWords splits every argument on white space, lower-cases and drops duplicates.
func queryWords(args []string) []string {
	var words []string
	for _, a := range args {
		for _, w := range strings.Fields(strings.ToLower(a)) {
			if !slices.Contains(words, w) {
				words = append(words, w)
			}
		}
	}
	return words
}

// commonWords do not decide which page answers a question; `berimbau help help` lists
// them.
var commonWords = []string{"a", "an", "the", "is", "it", "do", "does", "how", "much", "with", "use"}

// scoringWords returns words, as queryWords returns them, without the common ones, or
// all of them when every one is common.
func scoringWords(words []string) []string {
	var kept []string
	for _, w := range words {
		if !slices.Contains(commonWords, w) {
			kept = append(kept, w)
		}
	}
	if len(kept) == 0 {
		return words
	}
	return kept
}

// wordsIn are the words that text, in any case, holds.
func wordsIn(text string, words []string) []string {
	text = strings.ToLower(text)
	var held []string
	for _, w := range words {
		if strings.Contains(text, w) {
			held = append(held, w)
		}
	}
	return held
}

// pageHead is where a page says what it is about: its name and the first two
// paragraphs of its text, which are the usage block and the summary of a command page
// and the title and the introduction of a topic.
func pageHead(p helpPage) string {
	paragraphs := strings.SplitN(p.text, "\n\n", 3)
	return p.name + "\n" + strings.Join(paragraphs[:min(len(paragraphs), 2)], "\n\n")
}

func isLetterOrDigit(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// holdsWhole says whether text, in any case, holds word as a whole word, alone or with
// one more s: no letter or digit right before it, nor right after. A word that ends in
// neither, such as "[", ends itself. word is lower case and not empty.
func holdsWhole(text, word string) bool {
	text = strings.ToLower(text)
	ends := func(at int) bool { return at == len(text) || !isLetterOrDigit(text[at]) }
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		at, after := from+i, from+i+len(word)
		if (at == 0 || !isLetterOrDigit(text[at-1])) &&
			(!isLetterOrDigit(word[len(word)-1]) || ends(after) || text[after] == 's' && ends(after+1)) {
			return true
		}
		from = at + 1
	}
}

// headWords counts the words that the head of p holds as whole words.
func headWords(p helpPage, words []string) (n int) {
	head := pageHead(p)
	for _, w := range words {
		if holdsWhole(head, w) {
			n++
		}
	}
	return n
}

// searchPages returns every page that holds one of the words or more, anywhere and also
// inside a longer word. First come those whose head holds more of the words as whole
// words, then those that hold more of the words, then those with more matching lines,
// then in the order given. The words are lower case, as queryWords returns them.
func searchPages(pages []helpPage, words []string) []helpMatch {
	type line struct {
		at, words int
		text      string
	}
	type found struct {
		match helpMatch
		head  int // the words the head holds whole
		lines int // every matching line, not only those shown
	}
	var all []found
	for _, p := range pages {
		held := wordsIn(p.text, words)
		if len(held) == 0 {
			continue
		}
		var matching []line
		for i, text := range strings.Split(p.text, "\n") {
			if n := len(wordsIn(text, words)); n > 0 {
				matching = append(matching, line{i, n, strings.TrimSpace(text)})
			}
		}
		count := len(matching)
		slices.SortStableFunc(matching, func(a, b line) int { return cmp.Compare(b.words, a.words) })
		matching = matching[:min(count, maxMatchLines)]
		slices.SortFunc(matching, func(a, b line) int { return cmp.Compare(a.at, b.at) })
		m := helpMatch{Page: p.name, Command: p.open, Words: held}
		for _, l := range matching {
			m.Lines = append(m.Lines, l.text)
		}
		all = append(all, found{m, headWords(p, words), count})
	}
	slices.SortStableFunc(all, func(a, b found) int {
		return cmp.Or(cmp.Compare(b.head, a.head), cmp.Compare(len(b.match.Words), len(a.match.Words)),
			cmp.Compare(b.lines, a.lines))
	})
	matches := []helpMatch{} // [] in JSON, not null
	for _, f := range all {
		matches = append(matches, f.match)
	}
	return matches
}

// highlight puts in bold every part of line that is one of the words, in any case.
// Parts that overlap or touch are one span. The pages are ASCII, so an offset in the
// lower-cased line is an offset in the line.
func highlight(line string, words []string) string {
	lower := strings.ToLower(line)
	marked := make([]bool, len(line))
	for _, w := range words {
		for i := range marked {
			if strings.HasPrefix(lower[i:], w) {
				for j := i; j < i+len(w); j++ {
					marked[j] = true
				}
			}
		}
	}
	var b strings.Builder
	for i := range len(line) {
		if marked[i] && (i == 0 || !marked[i-1]) {
			b.WriteString(boldOn)
		}
		b.WriteByte(line[i])
		if marked[i] && (i == len(line)-1 || !marked[i+1]) {
			b.WriteString(boldOff)
		}
	}
	return b.String()
}

// topMatches cuts matches to the first maxMatches and counts those left out.
func topMatches(matches []helpMatch) ([]helpMatch, int) {
	n := min(len(matches), maxMatches)
	return matches[:n], len(matches) - n
}

// writeMatches prints the matches as text, with the words in bold when bold is set, and
// then how many more pages matched, when more is not zero.
func writeMatches(w io.Writer, matches []helpMatch, more int, bold bool) {
	if len(matches) == 0 {
		fmt.Fprintf(w, "no help page has these words\n\ntopics (berimbau help <topic>):\n  %s\n", strings.Join(topics, "\n  "))
		return
	}
	for i, m := range matches {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s  %s\n", m.Page, m.Command)
		for _, l := range m.Lines {
			if bold {
				l = highlight(l, m.Words)
			}
			fmt.Fprintf(w, "    %s\n", l)
		}
	}
	switch {
	case more == 1:
		fmt.Fprint(w, "\n1 more page matched; --all shows it\n")
	case more > 1:
		fmt.Fprintf(w, "\n%d more pages matched; --all shows them\n", more)
	}
}

// helpSearch runs `berimbau help search`; args are what follows search. --all and --json
// are its only flags: every other argument is a word, and after "--" every argument is.
// Without --all it prints the first maxMatches pages, in text and as JSON.
func helpSearch(args []string, stdout, stderr io.Writer) int {
	asJSON, all := false, false
	var given []string
	for i, a := range args {
		if a == "--" {
			given = append(given, args[i+1:]...)
			break
		}
		switch {
		case a == "--"+helpFlagNames[1]:
			asJSON = true
			continue
		case a == "--"+helpFlagNames[0]:
			all = true
			continue
		}
		given = append(given, a)
	}
	words := scoringWords(queryWords(given))
	if len(words) == 0 {
		fmt.Fprintln(stderr, searchUsage)
		return exitInvalid
	}
	matches, more := searchPages(helpPages(), words), 0
	if !all {
		matches, more = topMatches(matches)
	}
	if asJSON {
		if err := render(stdout, matches, true); err != nil {
			return exitCode(stderr, "help", err)
		}
		return exitOK
	}
	writeMatches(stdout, matches, more, isTerminal(stdout))
	return exitOK
}

package cli

// The list the guided init shows on a terminal: the person moves with the arrows and
// presses Enter. picker is the model, with no I/O; guide.pick runs it on the terminal.

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// option is one line of a picker. hint is one line.
type option struct{ value, label, hint string }

// picker is a question with its options, the one the cursor is on, the default and why
// it is the default.
type picker struct {
	question string
	options  []option
	cursor   int
	def      int
	why      string
}

type pickResult int

const (
	pickNone      pickResult = iota
	pickDone                 // the choice is options[cursor].value
	pickCancelled            // there is no choice
)

// press is the picker after k.
func (p picker) press(k key) (picker, pickResult) {
	switch {
	case k.code == keyUp, k.code == keyRune && k.r == 'k':
		p.cursor = max(0, p.cursor-1)
	case k.code == keyDown, k.code == keyRune && k.r == 'j':
		p.cursor = min(len(p.options)-1, p.cursor+1)
	case k.code == keyEnter:
		return p, pickDone
	case k.code == keyEsc, k.code == keyCtrlC, k.code == keyCtrlD:
		return p, pickCancelled
	case k.code == keyRune:
		// A first letter moves and does not pick: n then Enter, as typed at a prompt,
		// must not take a default of yes.
		for i, o := range p.options {
			if first, _ := utf8.DecodeRuneInString(o.value); unicode.ToLower(first) == unicode.ToLower(k.r) {
				p.cursor = i
				break
			}
		}
	}
	return p, pickNone
}

// view is the lines of the picker, none wider than width.
func (p picker) view(width int) []string {
	lines := []string{cut(p.question, width)}
	labels := 0
	for _, o := range p.options {
		labels = max(labels, utf8.RuneCountInString(o.label))
	}
	for i, o := range p.options {
		mark := "  "
		if i == p.cursor {
			mark = "> "
		}
		line := mark + o.label
		if o.hint != "" {
			line = fmt.Sprintf("%s%-*s  %s", mark, labels, o.label, o.hint)
		}
		if i == p.def {
			line += " (default)"
		}
		lines = append(lines, cut(line, width))
	}
	return append(lines, wrap(p.why, width)...)
}

// wrap breaks s into lines of at most cols runes, between words where it can.
func wrap(s string, cols int) []string {
	cols = max(1, cols)
	var lines []string
	line := ""
	for _, word := range strings.Fields(clean(s)) {
		if line != "" && utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) <= cols {
			line += " " + word
			continue
		}
		if line != "" {
			lines = append(lines, line)
		}
		rest := []rune(word)
		for ; len(rest) > cols; rest = rest[cols:] {
			lines = append(lines, string(rest[:cols]))
		}
		line = string(rest)
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// pick shows p on the terminal and returns the value the person picks. The terminal is
// raw only while the list is open, and from before it is drawn, so that a key typed as
// soon as it shows is not echoed.
func (g guide) pick(p picker) (string, error) {
	restore, err := rawMode(g.tty)
	if err != nil {
		return "", err
	}
	defer restore()
	shown := 0 // lines on the screen, to draw over
	show := func(lines ...string) {
		if shown > 0 {
			fmt.Fprintf(g.out, "\x1b[%dA\r\x1b[J", shown)
		}
		fmt.Fprint(g.out, strings.Join(lines, "\n")+"\n")
		shown = len(lines)
	}
	for {
		show(p.view(g.width())...)
		k, err := readKey(g.in)
		if err != nil {
			fmt.Fprintln(g.out)
			if errors.Is(err, io.EOF) {
				return "", errNoAnswer
			}
			return "", err
		}
		var result pickResult
		switch p, result = p.press(k); result {
		case pickDone:
			value := p.options[p.cursor].value
			show(p.question + ": " + value)
			return value, nil
		case pickCancelled:
			fmt.Fprintln(g.out)
			return "", errNoAnswer
		}
	}
}

// Package lessons collects the reasons people gave on a board, groups the ones that
// say the same thing and tells which of them a check already quotes. It is pure: the
// caller passes the histories in; it does no I/O, reads no clock and calls no model.
package lessons

import (
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"berimbau/internal/event"
	"berimbau/internal/eventlog"
	"berimbau/internal/stats"
)

const (
	// MinSharedLine is the length, in characters, a normalized line must have to group
	// two reasons on its own, and to be quoted from a check's failed output.
	MinSharedLine = 12
	// MinTokens is the fewest tokens a reason needs to group by token overlap.
	MinTokens = 3
	// MinJaccard is the least Jaccard index of two token sets that groups them.
	MinJaccard = 0.6
	// minSubstance is the fewest letters and digits a line needs, beyond its
	// placeholders, to be quoted from a check.
	minSubstance = 4
)

// outcomeNeedsHuman is the run_ended outcome of an agent that asked for a person.
const outcomeNeedsHuman = "needs_human"

// outcomePass is the check_result outcome of a check that passed.
const outcomePass = "pass"

// Reason is one collected reason. ID is the event id, used for order and dedupe.
type Reason struct {
	Card string
	Kind event.Kind
	Text string
	ID   string
}

// Group is reasons that say the same thing.
type Group struct {
	Key         string // the first normalized line of the group's first reason
	Count       int
	First, Last string // card ids of the first and the last reason
	Sample      string // the first reason's text
	Kinds       map[event.Kind]int
	Checks      []string // names of the checks it quotes, sorted

	lines []string // the first reason's normalized lines, what Similar compares to
	norm  []string // every reason's normalized text, what Mark searches
}

// Caught reports whether a check already quotes the group.
func (g Group) Caught() bool { return len(g.Checks) > 0 }

// Collect reads the reasons of people in the window, once per event id, in event-id
// order. The note of an approved counts only when it answers an agent that ended with
// needs_human: the card's latest run_ended or check_result is that run_ended and no
// approved or rejected came since.
func Collect(hs []eventlog.History, w stats.Window) []Reason {
	seen := map[string]bool{}
	byCard := map[string][]eventlog.Record{}
	for _, h := range hs {
		for _, r := range h.Records {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			byCard[r.Card] = append(byCard[r.Card], r)
		}
	}
	var out []Reason
	for card, rs := range byCard {
		sort.Slice(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
		asked := false
		for _, r := range rs {
			text, ok := "", false
			switch r.Kind {
			case event.RunEnded, event.RunLimited:
				var d event.RunEndedData
				asked = json.Unmarshal(r.Data, &d) == nil && d.Outcome == outcomeNeedsHuman
			case event.CheckResult:
				asked = false
			case event.Rejected:
				text, ok = r.Text["reason"], true
				asked = false
			case event.Approved:
				text, ok = r.Text["note"], asked
				asked = false
			case event.Moved, event.Stopped, event.Cancelled:
				text, ok = r.Text["reason"], true
			}
			if !ok || strings.TrimSpace(text) == "" || !w.Has(r) || !stats.ByPerson(r) {
				continue
			}
			out = append(out, Reason{Card: card, Kind: r.Kind, Text: text, ID: r.ID})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

var (
	cardRE = regexp.MustCompile(`\b[0-7][0-9a-hjkmnp-tv-z]{25}\b|\bcard/[0-9a-z]{8}\b`)
	shaRE  = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	pathRE = regexp.MustCompile(`\S*/\S+`)
	numRE  = regexp.MustCompile(`\d+`)
	spaRE  = regexp.MustCompile(`[ \t\r\f\v]+`)
	holdRE = regexp.MustCompile(`<(?:sha|card|path|n)>`)
)

// Lines is the normalized, non-empty lines of s. Normalizing lower-cases s and replaces
// what changes from one failure to the next with fixed tokens: card ids (<card>, the
// 26-character id and card/<id8>) first, so an id made only of hex digits is not taken
// for a sha; then shas that contain a digit (<sha>); paths (<path>); numbers (<n>).
// Whitespace collapses, each line is trimmed and empty lines are dropped.
func Lines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ToLower(s), "\n") {
		l = cardRE.ReplaceAllString(l, "<card>")
		l = shaRE.ReplaceAllStringFunc(l, func(m string) string {
			if strings.ContainsAny(m, "0123456789") {
				return "<sha>"
			}
			return m
		})
		l = pathRE.ReplaceAllString(l, "<path>")
		l = numRE.ReplaceAllString(l, "<n>")
		l = strings.TrimSpace(spaRE.ReplaceAllString(l, " "))
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// Similar reports whether two reasons, as Lines, say the same thing: they share a line
// of MinSharedLine characters or more, or both have MinTokens tokens or more and the
// Jaccard index of their token sets is at least MinJaccard.
func Similar(a, b []string) bool {
	for _, l := range a {
		if utf8.RuneCountInString(l) >= MinSharedLine && slices.Contains(b, l) {
			return true
		}
	}
	ta, tb := tokens(a), tokens(b)
	if len(ta) < MinTokens || len(tb) < MinTokens {
		return false
	}
	inter := 0
	for t := range ta {
		if tb[t] {
			inter++
		}
	}
	return float64(inter)/float64(len(ta)+len(tb)-inter) >= MinJaccard
}

func tokens(ls []string) map[string]bool {
	m := map[string]bool{}
	for _, l := range ls {
		for _, t := range strings.Fields(l) {
			m[t] = true
		}
	}
	return m
}

// Cluster groups rs in one pass in event-id order: a reason joins the first group whose
// first reason it is Similar to, else opens one. The result is sorted by Count
// descending, then Key.
func Cluster(rs []Reason) []Group {
	rs = slices.Clone(rs)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ID < rs[j].ID })
	var gs []Group
	for _, r := range rs {
		ls := Lines(r.Text)
		if len(ls) == 0 {
			continue
		}
		i := slices.IndexFunc(gs, func(g Group) bool { return Similar(g.lines, ls) })
		if i < 0 {
			gs = append(gs, Group{Key: ls[0], First: r.Card, Sample: r.Text, Kinds: map[event.Kind]int{}, lines: ls})
			i = len(gs) - 1
		}
		g := &gs[i]
		g.Count++
		g.Last = r.Card
		g.Kinds[r.Kind]++
		g.norm = append(g.norm, strings.Join(ls, "\n"))
	}
	sort.SliceStable(gs, func(i, j int) bool {
		if gs[i].Count != gs[j].Count {
			return gs[i].Count > gs[j].Count
		}
		return gs[i].Key < gs[j].Key
	})
	return gs
}

// Failure is the output of a check that did not pass.
type Failure struct{ Check, Text string }

// Failures reads the check_result events whose outcome is not pass and that kept output,
// of the checks that exist (names). It is not bound to a window: a failure from before it
// can be quoted inside it.
func Failures(hs []eventlog.History, checks []string) []Failure {
	var out []Failure
	seen := map[string]bool{}
	for _, h := range hs {
		for _, r := range h.Records {
			if r.Kind != event.CheckResult || seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			var d event.CheckResultData
			if json.Unmarshal(r.Data, &d) != nil || d.Outcome == outcomePass ||
				r.Text["output"] == "" || !slices.Contains(checks, d.Check) {
				continue
			}
			out = append(out, Failure{Check: d.Check, Text: r.Text["output"]})
		}
	}
	return out
}

// Mark fills Checks: a group names a check when one of its reasons contains a line of
// that check's failed output, normalized, of MinSharedLine characters or more that is
// not only placeholders.
func Mark(gs []Group, fs []Failure) {
	// Once per failure, not per group: normalizing is nearly all the work.
	quotes := make([][]string, len(fs))
	for i, f := range fs {
		quotes[i] = slices.DeleteFunc(Lines(f.Text), func(l string) bool { return !quotable(l) })
	}
	for i := range gs {
		g := &gs[i]
		g.Checks = nil
		for j, f := range fs {
			if !slices.Contains(g.Checks, f.Check) && g.quotesAny(quotes[j]) {
				g.Checks = append(g.Checks, f.Check)
			}
		}
		sort.Strings(g.Checks)
	}
}

// quotesAny is whether one of the group's reasons holds one of lines.
func (g Group) quotesAny(lines []string) bool {
	return slices.ContainsFunc(lines, func(l string) bool {
		return slices.ContainsFunc(g.norm, func(n string) bool { return strings.Contains(n, l) })
	})
}

func quotable(l string) bool {
	if utf8.RuneCountInString(l) < MinSharedLine {
		return false
	}
	n := 0
	for _, r := range holdRE.ReplaceAllString(l, "") {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			n++
		}
	}
	return n >= minSubstance
}

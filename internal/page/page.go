// Package page maps an event to the ai-memory page that stores it and back: paths,
// the body format, the envelope lint and the port of ai-memory's sanitizer. No I/O.
package page

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"berimbau/internal/event"
)

// Page holds the memory_write_page fields berimbau sets; create_only is implied. The
// store's NewPage has the same fields.
type Page struct {
	Path, Body, Kind, Abstract, Tier string
	Tags                             []string
	Pinned                           bool
}

const (
	envelopeOpen = "```json berimbau-event/1"
	envelopeEnd  = "```"
	textHeading  = "## text:"
	tier         = "semantic"
)

var (
	ErrUndecodable   = errors.New("page: undecodable")
	ErrPathMismatch  = errors.New("page: envelope does not match its path")
	ErrUnknownLayout = errors.New("page: not an event or claim path")
)

func EventPath(card, id string) string   { return "cards/" + card + "/events/" + id + ".md" }
func ClaimPath(card, slot string) string { return "cards/" + card + "/claims/" + slot + ".md" }
func BoardEventPath(id string) string    { return "board/events/" + id + ".md" }

var (
	pathRE      = regexp.MustCompile(`^cards/([^/]+)/(events|claims)/([^/]+)\.md$`)
	boardPathRE = regexp.MustCompile(`^board/events/([^/]+)\.md$`)
)

// KeyPath is the reservation page of a card key. ParsePath does not know it, so no load
// reads it.
func KeyPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "keys/" + hex.EncodeToString(sum[:]) + ".md"
}

// keyOf is the key of a card_created event, "" when it has none or is not one.
func keyOf(e event.Event) string {
	var d event.CardCreatedData
	if e.Kind != event.CardCreated || json.Unmarshal(e.Data, &d) != nil {
		return ""
	}
	return d.Key
}

// EncodeKey is the reservation of a keyed card_created event: Encode's page, with its
// lint and self-check, at KeyPath. It holds the whole event, so any caller can finish it.
func EncodeKey(e event.Event) (Page, error) {
	key := keyOf(e)
	if key == "" {
		return Page{}, fmt.Errorf("page: %s %s has no key", e.Kind, e.ID)
	}
	p, err := Encode(e)
	if err != nil {
		return Page{}, err
	}
	p.Path, p.Kind, p.Tags = KeyPath(key), "berimbau.key", []string{"berimbau", "key"}
	return p, nil
}

// DecodeKey reads a reservation's body back into its event, tolerant as Decode is.
func DecodeKey(body string) (event.Event, error) {
	e, lines, err := envelope("a key reservation", body)
	if err != nil {
		return event.Event{}, err
	}
	if keyOf(e) == "" || e.Card != e.ID {
		return event.Event{}, fmt.Errorf("%w: a key reservation holds no keyed card_created", ErrUndecodable)
	}
	e.Text = decodeText(lines)
	return e, nil
}

// ParsePath splits an event path (name = event id) or a claim path (name = slot). A
// board event path has card "" and name = event id; a card path never has card "".
func ParsePath(path string) (card string, claim bool, name string, ok bool) {
	if m := boardPathRE.FindStringSubmatch(path); m != nil {
		return "", false, m[1], true
	}
	m := pathRE.FindStringSubmatch(path)
	if m == nil {
		return "", false, "", false
	}
	return m[1], m[2] == "claims", m[3], true
}

// Encode validates e and builds its page. It refuses an event whose H1, envelope,
// tags or abstract ai-memory's sanitizer would rewrite, since those are machine-read.
func Encode(e event.Event) (Page, error) {
	if err := event.Validate(e); err != nil {
		return Page{}, err
	}
	data, err := event.DecodeData(e.Kind, e.Data)
	if err != nil {
		return Page{}, err
	}
	if err := Lint(data); err != nil {
		return Page{}, err
	}
	envelope, err := json.Marshal(e)
	if err != nil {
		return Page{}, fmt.Errorf("page: envelope: %w", err)
	}
	path := EventPath(e.Card, e.ID)
	if c, ok := data.(*event.ClaimedData); ok {
		if c.Slot == "" {
			return Page{}, fmt.Errorf("page: claimed %s has no slot", e.ID)
		}
		path = ClaimPath(e.Card, c.Slot)
	}
	h1 := "# " + string(e.Kind) + " · " + e.Step + " · " + e.ID
	tags := []string{"berimbau", "card:" + e.Card, "step:" + e.Step}
	if e.Kind.Board() {
		path = BoardEventPath(e.ID)
		h1 = "# " + string(e.Kind) + " · board · " + e.ID
		tags = []string{"berimbau", "board"}
	}
	if r, ok := data.(*event.RejectedData); ok {
		h1 = "# " + string(e.Kind) + " · " + r.From + " · " + e.ID
	}
	if e.Run != nil {
		tags = append(tags, "run:"+*e.Run)
	}
	p := Page{
		Path:     path,
		Body:     h1 + "\n\n" + envelopeOpen + "\n" + string(envelope) + "\n" + envelopeEnd + "\n" + textSections(e),
		Kind:     "berimbau." + string(e.Kind),
		Abstract: abstract(e, data),
		Tier:     tier,
		Tags:     tags,
		Pinned:   true,
	}
	return p, selfCheck(p, h1, string(envelope))
}

func selfCheck(p Page, h1, envelope string) error {
	var parts []string
	reason := ""
	check := func(part, s string) {
		if Scrub(s) != s {
			parts = append(parts, part)
			if reason == "" {
				reason = firstRewrite(s)
			}
		}
	}
	check("the H1", h1)
	check("the envelope", envelope)
	for _, t := range p.Tags {
		check(fmt.Sprintf("tag %q", t), t)
	}
	check("the abstract", p.Abstract)
	if parts == nil {
		return nil
	}
	return fmt.Errorf("page: ai-memory's sanitizer would rewrite %s of %s (%s); every name must survive page.Scrub",
		strings.Join(parts, ", "), p.Path, reason)
}

// textSections writes each text section under one fence, one backtick longer than
// the longest backtick run in any section. Content cannot hold a line of that many
// backticks, so a heading followed by that fence is always a real section start.
func textSections(e event.Event) string {
	longest := 2
	for _, s := range e.Text {
		run := 0
		for _, c := range s {
			if c == '`' {
				run++
				longest = max(longest, run)
			} else {
				run = 0
			}
		}
	}
	fence := strings.Repeat("`", longest+1)
	var b strings.Builder
	for _, name := range event.TextNames(e.Kind) {
		s, ok := e.Text[name]
		if !ok {
			continue
		}
		b.WriteString("\n" + textHeading + name + "\n\n" + fence + "text\n" + s + "\n" + fence + "\n")
	}
	return b.String()
}

func abstract(e event.Event, data any) string {
	parts := []string{string(e.Kind), e.Step}
	switch d := data.(type) {
	case *event.StepEnteredData:
		if d.From != "" {
			parts = append(parts, "from", d.From)
		}
	case *event.MovedData:
		parts = []string{string(e.Kind), d.From, "to", d.To}
	case *event.ClaimedData:
		parts = append(parts, "by", e.Actor.Machine)
	case *event.RunStartedData:
		parts = append(parts, d.Agent, "attempt", strconv.Itoa(d.Attempt))
	case *event.RunEndedData:
		parts = append(parts, "attempt", strconv.Itoa(d.Attempt), d.Outcome)
	case *event.CheckResultData:
		parts = append(parts, d.Phase, d.Check, d.Outcome)
	case *event.InterruptedData:
		parts = append(parts, d.Reason)
	case *event.ParkedData:
		parts = append(parts, d.Status, d.Reason)
	case *event.TakenData:
		parts = append(parts, "by", e.Actor.Machine, "consent", d.Scope)
		if d.Auto {
			parts = append(parts, "automatic")
		}
	case *event.ApprovedData:
		parts = append(parts, "by", e.Actor.ID)
	case *event.RejectedData:
		parts = []string{string(e.Kind), d.From, "to", d.To, "by", e.Actor.ID}
	case *event.AssignedData:
		parts = []string{string(e.Kind), d.Scope, "to", cmp.Or(d.To, "none")}
	case *event.FlowVersionSetData:
		parts = []string{string(e.Kind), d.Tree[:min(12, len(d.Tree))], "min_engine", cmp.Or(d.MinEngine, "none")}
	}
	return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
}

// Decode reads a page body back into its event. It is tolerant: unknown kinds and
// unknown data fields are kept, and a text section whose closing fence a redaction
// ate ends at the next section or at EOF. The envelope must match the path: an event
// page's id and card, or a claim page's card and slot.
func Decode(path, body string) (event.Event, error) {
	card, claim, name, ok := ParsePath(path)
	if !ok {
		return event.Event{}, fmt.Errorf("%w: %s", ErrUnknownLayout, path)
	}
	e, rest, err := envelope(path, body)
	if err != nil {
		return event.Event{}, err
	}
	if e.Card != card {
		return event.Event{}, fmt.Errorf("%w: %s holds card %q", ErrPathMismatch, path, e.Card)
	}
	if claim {
		var d struct{ Slot string }
		if e.Kind != event.Claimed || json.Unmarshal(e.Data, &d) != nil || d.Slot != name {
			return event.Event{}, fmt.Errorf("%w: %s holds a %s event for slot %q", ErrPathMismatch, path, e.Kind, d.Slot)
		}
	} else if e.ID != name {
		return event.Event{}, fmt.Errorf("%w: %s holds id %q", ErrPathMismatch, path, e.ID)
	}
	e.Text = decodeText(rest)
	return e, nil
}

// envelope reads the envelope block of a body and returns the lines after it.
func envelope(path, body string) (event.Event, []string, error) {
	lines := strings.Split(body, "\n")
	open := -1
	for i, l := range lines {
		if l == envelopeOpen {
			open = i
			break
		}
	}
	if open < 0 {
		return event.Event{}, nil, fmt.Errorf("%w: %s has no %s block", ErrUndecodable, path, envelopeOpen)
	}
	end := open + 1
	for end < len(lines) && lines[end] != envelopeEnd {
		end++
	}
	var e event.Event
	if err := json.Unmarshal([]byte(strings.Join(lines[open+1:end], "\n")), &e); err != nil {
		return event.Event{}, nil, fmt.Errorf("%w: %s: %v", ErrUndecodable, path, err)
	}
	return e, lines[min(end+1, len(lines)):], nil
}

var openFence = regexp.MustCompile("^(`{3,})text$")

// sectionStart reports whether lines[i:] opens a text section with a fence of n
// backticks (n = 0: any fence of three or more).
func sectionStart(lines []string, i, n int) (name string, fence int, ok bool) {
	if i+2 >= len(lines) || !strings.HasPrefix(lines[i], textHeading) || lines[i+1] != "" {
		return "", 0, false
	}
	m := openFence.FindStringSubmatch(lines[i+2])
	if m == nil || (n > 0 && len(m[1]) != n) {
		return "", 0, false
	}
	return strings.TrimPrefix(lines[i], textHeading), len(m[1]), true
}

func isClosingFence(line string, n int) bool {
	return len(line) >= n && strings.Trim(line, "`") == ""
}

func decodeText(lines []string) map[string]string {
	var text map[string]string
	n := 0
	for i := 0; i < len(lines); {
		name, fence, ok := sectionStart(lines, i, n)
		if !ok {
			i++
			continue
		}
		n = fence
		from, j := i+3, i+3
		closed := false
		for ; j < len(lines); j++ {
			if isClosingFence(lines[j], n) {
				closed = true
				break
			}
			if _, _, next := sectionStart(lines, j, n); next {
				break
			}
		}
		content := lines[from:j]
		if !closed && len(content) > 0 && content[len(content)-1] == "" {
			content = content[:len(content)-1]
		}
		if text == nil {
			text = map[string]string{}
		}
		if _, dup := text[name]; !dup {
			text[name] = strings.Join(content, "\n")
		}
		i = j
		if closed {
			i++
		}
	}
	return text
}

// SafeName is the check for a name that will reach an envelope (step, agent, check,
// machine): the safe charset, and no rewrite by ai-memory's sanitizer.
func SafeName(s string) error {
	if !event.SafeID(s) {
		return fmt.Errorf("name %q must match ^[a-z0-9][a-z0-9_.:-]{0,63}$", s)
	}
	if got := Scrub(s); got != s {
		return fmt.Errorf("name %q would be stored as %q by ai-memory's sanitizer (%s); choose another name", s, got, firstRewrite(s))
	}
	return nil
}

// firstRewrite names the first sanitizer step that changes s.
func firstRewrite(s string) string {
	if stripControl(s) != s {
		return "it strips terminal escapes and control characters"
	}
	for _, r := range rules {
		if sp := r.spans(s); len(sp) > 0 {
			return fmt.Sprintf("its %s rule matches %q", r.label, s[sp[0][0]:sp[0][1]])
		}
	}
	return "it redacts a match split by invisible characters"
}

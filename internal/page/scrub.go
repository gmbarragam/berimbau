package page

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Scrub is a port of ai-memory's built-in sanitizer (ai-memory-core/src/sanitize.rs,
// Sanitizer::scrub with no extra patterns and no allowlist): what the server stores
// for a page body, title, tag or abstract. Golden vectors captured from a real server
// pin it (testdata/scrub/golden.json).
//
// Rust's regex classes are Unicode-aware and Go's are ASCII, so the patterns below are
// the Rust ones with \s, \S and \d spelled out as Unicode classes. Go has no Unicode
// \b: a leading \b is checked in code (rule.wordStart) and a trailing one consumes
// the next character outside the redacted span (the "secret" groups).
func Scrub(input string) string {
	out := stripControl(input)
	for _, r := range rules {
		if strings.IndexFunc(out, isDefaultIgnorable) >= 0 {
			out = redact(out, newShadow(out), r)
		}
		out = redact(out, nil, r)
	}
	return out
}

const ws = `\t\n\v\f\r \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`

var wordClass = `\p{L}\p{M}\p{Nd}\p{Pc}\p{Nl}\x{200C}\x{200D}` + rangeClass(unicode.Other_Alphabetic)

// isWord is Rust's Unicode \w: Alphabetic, marks, decimal digits, connector
// punctuation and the joiners.
func isWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.In(r, unicode.Nd, unicode.Pc, unicode.Nl, unicode.Other_Alphabetic) ||
		r == 0x200c || r == 0x200d
}

func rangeClass(t *unicode.RangeTable) string {
	var b strings.Builder
	add := func(lo, hi, stride uint32) {
		if stride == 1 {
			fmt.Fprintf(&b, `\x{%X}-\x{%X}`, lo, hi)
			return
		}
		for c := lo; c <= hi; c += stride {
			fmt.Fprintf(&b, `\x{%X}`, c)
		}
	}
	for _, r := range t.R16 {
		add(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
	}
	for _, r := range t.R32 {
		add(r.Lo, r.Hi, r.Stride)
	}
	return b.String()
}

type rule struct {
	re    *regexp.Regexp
	label string
	// wordStart: the Rust pattern opens with \b, checked against Unicode word characters.
	wordStart bool
}

func newRule(pattern, label string, wordStart bool) rule {
	p := strings.NewReplacer(
		`\s`, `[`+ws+`]`,
		`\S`, `[^`+ws+`]`,
		`[^:/\s]`, `[^:/`+ws+`]`,
		`[^@\s]`, `[^@`+ws+`]`,
		`[^\s]`, `[^`+ws+`]`,
		`[^\\/\s]`, `[^\\/`+ws+`]`,
		`\d`, `\p{Nd}`,
		`\w`, `[`+wordClass+`]`,
		`\W`, `[^`+wordClass+`]`,
	).Replace(pattern)
	return rule{re: regexp.MustCompile(p), label: label, wordStart: wordStart}
}

// The trailing-boundary rewrites: Rust's `X\b` becomes `(?P<secret>X)` followed by
// what \b demands of the next character, consumed outside the secret group.
// After a word character: end of text or a non-word character. After `-`: a word
// character.
const (
	afterWord   = `(?:$|\W)`
	afterHyphen = `\w`
)

var rules = []rule{
	newRule(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`, "private_key", false),
	newRule(`(?P<secret>-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----(?:(?:\r?\n|(?:\\r)?\\n)[ \t]*(?:(?:Proc-Type|DEK-Info|Version|Comment|Hash):[^\r\n\\]*)?)*?(?:(?:\r?\n|(?:\\r)?\\n)[ \t]*[A-Za-z0-9+/=]{16,}[ \t]*)+)(?:\r?(?m:$)|["'\\…]|\.\.\.)`, "private_key", false),
	newRule(`(?i)bearer\s+[A-Za-z0-9._\-+/=]{16,}`, "bearer_token", false),
	newRule(`sk-[A-Za-z0-9_\-]{16,}`, "api_key", false),
	newRule(`(?:sk|rk)_live_[A-Za-z0-9_\-]{16,}`, "stripe_key", false),
	newRule(`gh[pousr]_[A-Za-z0-9]{20,}`, "github_token", false),
	newRule(`github_pat_[A-Za-z0-9_]{20,}`, "github_token", false),
	// \b(?:AKIA|ASIA)[0-9A-Z]{16}\b
	newRule(`(?P<secret>(?:AKIA|ASIA)[0-9A-Z]{16})`+afterWord, "aws_key", true),
	newRule(`AIza[A-Za-z0-9_\-]{30,}`, "google_api_key", false),
	newRule(`AQ\.Ab[A-Za-z0-9_\-]{30,}`, "google_api_key", false),
	newRule(`1//[0-9A-Za-z_\-]{20,}`, "google_oauth", false),
	newRule(`EAA[A-Za-z0-9]{20,}`, "meta_token", false),
	// \b\d{6,10}:(?:AA[A-Za-z0-9_\-]{30,}|[A-Za-z0-9_\-]{34,35})\b, with the last
	// character split out so the greedy order of lengths is kept.
	newRule(`(?P<secret>\d{6,10}:(?:AA[A-Za-z0-9_\-]{29,}|[A-Za-z0-9_\-]{33,34}))`+
		`(?:(?P<secret>[A-Za-z0-9_])`+afterWord+`|(?P<secret>-)`+afterHyphen+`)`, "telegram_token", true),
	newRule(`pit-[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`, "ghl_token", false),
	newRule(`xox[abprs]-[A-Za-z0-9\-]{10,}`, "slack_token", false),
	newRule(`xapp-[A-Za-z0-9\-]{10,}`, "slack_token", false),
	newRule(`eyJ[A-Za-z0-9_\-]{16,}\.[A-Za-z0-9_\-]{16,}\.[A-Za-z0-9_\-]{16,}`, "jwt", false),
	newRule(`eyJ[A-Za-z0-9_\-+/]{40,}={0,2}`, "base64_json_token", false),
	newRule(`[a-zA-Z][a-zA-Z0-9+\-.]*://[^:/\s]+:[^@\s]+@[^\s]+`, "url_credentials", false),
	newRule(`(?i)[A-Za-z0-9_-]*(?:authentication|authorization|credentials?|password|passwd|apikey|accountkey|authtoken|[a-z0-9]*(?:api|auth|access|secret|security|private|session|refresh|client|consumer|subscription|app|bearer)-(?:key|token))"?\s*[=:]\s*(?:(?:basic|bearer|digest|token|apikey)\s+)?"?[A-Za-z0-9._~+/=-]{8,}`, "auth_header", true),
	newRule(`(?i)(ANTHROPIC_API_KEY|OPENAI_API_KEY|OPENROUTER_API_KEY|VOYAGE_API_KEY|MISTRAL_API_KEY|GROQ_API_KEY|HF_TOKEN|HUGGINGFACE_TOKEN|AWS_(SECRET_)?ACCESS_KEY[A-Z_]*|GITHUB_TOKEN|GH_TOKEN|GITLAB_TOKEN|GOOGLE_API_KEY|GEMINI_API_KEY|OLLAMA_API_KEY)"?\s*[=:]\s*\S+`, "env_secret", false),
	newRule(`(?i)[A-Z][A-Z0-9_]*_(KEY|TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|CREDENTIALS|PRIVATE_KEY)"?\s*[=:]\s*\S+`, "env_secret", true),
	newRule(`[A-Z][A-Z0-9_]*_(KEY_ID|PASSPHRASE|SIGNING_KEY|PEPPER|SALT)"?\s*[=:]\s*\S+`, "env_secret", true),
	newRule(`(?i)(?:[A-Za-z]:)?(?:[\\/][^\\/\s]+)*[\\/]\.ssh(?:[\\/][^\s]+)?`, "credential_path", false),
	newRule(`(?i)(?:[A-Za-z]:)?(?:[\\/][^\\/\s]+)*[\\/]\.aws(?:[\\/][^\s]+)?`, "credential_path", false),
	newRule(`(?i)(?:[A-Za-z]:)?(?:[\\/][^\\/\s]+)*[\\/]\.kube(?:[\\/][^\s]+)?`, "credential_path", false),
	newRule(`(?i)(?:[A-Za-z]:)?(?:[\\/][^\\/\s]+)*[\\/]\.config[\\/]gcloud(?:[\\/][^\s]+)?`, "credential_path", false),
	newRule(`(?i)(?:[A-Za-z]:)?(?:[\\/][^\\/\s]+)*[\\/]\.gnupg(?:[\\/][^\s]+)?`, "credential_path", false),
}

// spans returns the redacted spans of r over view, in order: Rust's find_iter, or
// captures_iter with the secret group when the rule has one.
func (r rule) spans(view string) [][2]int {
	var secret []int
	for i, name := range r.re.SubexpNames() {
		if name == "secret" {
			secret = append(secret, i)
		}
	}
	var out [][2]int
	for pos := 0; pos <= len(view); {
		m := r.re.FindStringSubmatchIndex(view[pos:])
		if m == nil {
			break
		}
		start, end := pos+m[0], pos+m[1]
		if r.wordStart && !boundary(view, start) {
			pos = sameWordnessEnd(view, start)
			continue
		}
		if len(secret) > 0 {
			start, end = -1, -1
			for _, g := range secret {
				if m[2*g] < 0 {
					continue
				}
				if start < 0 || pos+m[2*g] < start {
					start = pos + m[2*g]
				}
				end = max(end, pos+m[2*g+1])
			}
		}
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

// boundary is Unicode \b at byte offset i.
func boundary(s string, i int) bool {
	before, after := false, false
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		before = isWord(r)
	}
	if i < len(s) {
		r, _ := utf8.DecodeRuneInString(s[i:])
		after = isWord(r)
	}
	return before != after
}

// sameWordnessEnd is the end of the run starting at i whose characters are all word or
// all non-word, like s[i]. No offset inside it can be a boundary when i is not.
func sameWordnessEnd(s string, i int) int {
	r, n := utf8.DecodeRuneInString(s[i:])
	want := isWord(r)
	for i += n; i < len(s); i += n {
		r, n = utf8.DecodeRuneInString(s[i:])
		if isWord(r) != want {
			break
		}
	}
	return i
}

func redact(text string, sh *shadow, r rule) string {
	view := text
	if sh != nil {
		view = sh.text
	}
	var b strings.Builder
	copied, redacted := 0, false
	for _, m := range r.spans(view) {
		start, end := m[0], m[1]
		if sh != nil {
			start, end = sh.originalSpan(len(text), start, end)
		}
		if start < copied {
			continue
		}
		b.WriteString(text[copied:start])
		b.WriteString("[REDACTED:" + r.label + "]")
		copied, redacted = end, true
	}
	if !redacted {
		return text
	}
	b.WriteString(text[copied:])
	return b.String()
}

// shadow is text without its default-ignorable characters, with the original byte
// offset of each byte kept, so a match in the shadow maps back to the span it covers.
type shadow struct {
	text   string
	origin []int
}

func newShadow(text string) *shadow {
	var b strings.Builder
	origin := make([]int, 0, len(text))
	for i, c := range text {
		if isDefaultIgnorable(c) {
			continue
		}
		b.WriteRune(c)
		for j := range utf8.RuneLen(c) {
			origin = append(origin, i+j)
		}
	}
	return &shadow{text: b.String(), origin: origin}
}

func (s *shadow) originalSpan(textLen, start, end int) (int, int) {
	from := textLen
	if start < len(s.origin) {
		from = s.origin[start]
	}
	to := from
	if end > start && end-1 < len(s.origin) {
		to = s.origin[end-1] + 1
	}
	return from, to
}

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

func isStrippedControl(c rune) bool {
	return c <= 0x8 || c == 0xb || c == 0xc || (c >= 0xe && c <= 0x1f) || (c >= 0x7f && c <= 0x9f) ||
		(c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069)
}

func isHiddenTextChar(offset int, c rune) bool {
	return (c >= 0x2061 && c <= 0x2064) || (c >= 0xe0000 && c <= 0xe007f) || (c == 0xfeff && offset > 0)
}

func isDefaultIgnorable(c rune) bool {
	switch {
	case c == 0xad, c == 0x34f, c == 0x61c, c == 0x115f, c == 0x1160, c == 0x17b4, c == 0x17b5,
		c >= 0x180b && c <= 0x180f, c >= 0x200b && c <= 0x200f, c >= 0x202a && c <= 0x202e,
		c >= 0x2060 && c <= 0x206f, c == 0x3164, c >= 0xfe00 && c <= 0xfe0f, c == 0xfeff,
		c == 0xffa0, c >= 0xfff0 && c <= 0xfff8, c >= 0x1bca0 && c <= 0x1bca3,
		c >= 0x1d173 && c <= 0x1d17a, c >= 0xe0000 && c <= 0xe0fff:
		return true
	}
	return false
}

// emojiTagRunLen is the byte length of the tag characters closing an emoji flag
// sequence at the start of rest, or 0 when rest does not start with a whole run.
func emojiTagRunLen(rest string) int {
	n := 0
	for _, c := range rest {
		switch {
		case c >= 0xe0020 && c <= 0xe007e:
			n += utf8.RuneLen(c)
		case c == 0xe007f && n > 0:
			return n + utf8.RuneLen(c)
		default:
			return 0
		}
	}
	return 0
}

func stripControl(input string) string {
	s := escapes.ReplaceAllString(input, "")
	dirty := false
	for i, c := range s {
		if isStrippedControl(c) || isHiddenTextChar(i, c) {
			dirty = true
			break
		}
	}
	if !dirty {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		c, n := utf8.DecodeRuneInString(s[i:])
		next := i + n
		if c == 0x1f3f4 {
			tags := emojiTagRunLen(s[next:])
			b.WriteString(s[i : next+tags])
			i = next + tags
			continue
		}
		if !isStrippedControl(c) && !isHiddenTextChar(i, c) {
			b.WriteRune(c)
		}
		i = next
	}
	return b.String()
}

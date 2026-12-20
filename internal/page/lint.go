package page

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"berimbau/internal/event"
	"berimbau/internal/stamp"
)

// Key suffixes ai-memory's env_secret rules turn into a redaction that eats the value
// and the closing quote: `"resume_token": "abc"` would no longer be JSON.
var bannedKeySuffixes = []string{"_key", "_token", "_secret", "_password", "_passwd", "_credential",
	"_credentials", "_salt", "_pepper", "_passphrase"}

// maxHex is the longest *_hex value: event.MaxOpaque raw bytes.
const maxHex = 2 * event.MaxOpaque

// Lint checks event data before it reaches the envelope. No JSON key ends in a
// secret-looking suffix, no map appears (a map would be keyed by user-chosen names),
// a *_hex string is lowercase hex within the opaque cap, and every other string is
// "" or an identifier in the safe charset. Keys and maps are checked on the whole
// type, so nil pointers and empty slices are covered too.
func Lint(v any) error {
	t := reflect.TypeOf(v)
	if t == nil {
		return fmt.Errorf("page: lint: nil data")
	}
	if err := lintType(t, "data", map[reflect.Type]bool{}); err != nil {
		return err
	}
	return lintValue(reflect.ValueOf(v), "data", "")
}

// isTime reports a type whose JSON is a time string, so its fields are not walked.
func isTime(t reflect.Type) bool {
	return t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[stamp.Wall]()
}

type jsonField struct {
	name  string
	index int
}

// jsonFields lists the fields encoding/json writes for struct t, embedded structs
// flattened.
func jsonFields(t reflect.Type) []jsonField {
	var out []jsonField
	for i := range t.NumField() {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" {
			out = append(out, jsonField{"", i})
			continue
		}
		if tag == "" {
			tag = f.Name
		}
		out = append(out, jsonField{tag, i})
	}
	return out
}

func lintType(t reflect.Type, at string, seen map[reflect.Type]bool) error {
	if isTime(t) || seen[t] {
		return nil
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return lintType(t.Elem(), at, seen)
	case reflect.Map:
		return fmt.Errorf("page: lint: %s is a map; data may not be keyed by user-chosen names", at)
	case reflect.Interface, reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Complex64, reflect.Complex128:
		return fmt.Errorf("page: lint: %s has type %s, which has no fixed JSON shape", at, t)
	case reflect.Struct:
		for _, f := range jsonFields(t) {
			key := strings.ToLower(f.name)
			for _, s := range bannedKeySuffixes {
				if strings.HasSuffix(key, s) {
					return fmt.Errorf("page: lint: key %s.%s ends in %q, which ai-memory's sanitizer redacts with its value", at, f.name, s)
				}
			}
			if err := lintType(t.Field(f.index).Type, at+"."+f.name, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func lintValue(v reflect.Value, at, key string) error {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return lintValue(v.Elem(), at, key)
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := lintValue(v.Index(i), fmt.Sprintf("%s[%d]", at, i), key); err != nil {
				return err
			}
		}
	case reflect.Struct:
		if isTime(v.Type()) {
			return nil
		}
		for _, f := range jsonFields(v.Type()) {
			name, k := at+"."+f.name, f.name
			if f.name == "" {
				name, k = at, key
			}
			if err := lintValue(v.Field(f.index), name, k); err != nil {
				return err
			}
		}
	case reflect.String:
		s := v.String()
		if strings.HasSuffix(key, "_hex") {
			if !event.IsHex(s) || len(s) > maxHex {
				return fmt.Errorf("page: lint: %s must be lowercase hex of at most %d bytes", at, event.MaxOpaque)
			}
			return nil
		}
		if s != "" && callerFields[key] {
			return CallerText(at, key, s)
		}
		if s != "" && !event.SafeID(s) {
			return fmt.Errorf("page: lint: %s = %q must match ^[a-z0-9][a-z0-9_.:-]{0,63}$", at, s)
		}
	}
	return nil
}

// callerFields are the data keys that hold a caller's own words, not an identifier.
var callerFields = map[string]bool{"key": true, "answered_by": true, "paths": true}

// maxCallerText is the most bytes of one.
const maxCallerText = 200

// CallerText checks a short string a caller names something with, stored in data under
// field; what names it in the error. It refuses rather than rewrites, so what is stored
// is what was said.
func CallerText(what, field, s string) error {
	switch {
	case !utf8.ValidString(s):
		return fmt.Errorf("%s is not valid UTF-8", what)
	case strings.TrimSpace(s) == "":
		return fmt.Errorf("%s is blank", what)
	case strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }):
		return fmt.Errorf("%s holds a control character or a newline", what)
	case len(s) > maxCallerText:
		return fmt.Errorf("%s is %d bytes; at most %d", what, len(s), maxCallerText)
	}
	pair, err := json.Marshal(map[string]string{field: s})
	if err != nil {
		return err
	}
	for _, v := range []string{s, string(pair)} {
		if Scrub(v) != v {
			return fmt.Errorf("%s would be rewritten by ai-memory's sanitizer (%s)", what, firstRewrite(v))
		}
	}
	return nil
}

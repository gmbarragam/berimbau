package event

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"berimbau/internal/ids"
)

var safeID = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,63}$`)

// SafeID reports whether s fits the identifier charset. The charset alone does not
// make a name safe: it must also survive page.Scrub (see page.SafeName).
func SafeID(s string) bool { return safeID.MatchString(s) }

var lowerHex = regexp.MustCompile(`^(?:[0-9a-f]{2})*$`)

// IsHex reports whether s is lowercase hex of whole bytes ("" included).
func IsHex(s string) bool { return lowerHex.MatchString(s) }

// MaxOpaque is the largest opaque value (resume token, fingerprint) stored, in raw bytes.
const MaxOpaque = 4 << 10

// OpaqueHex encodes an opaque machine value for the envelope. A value over MaxOpaque
// is not stored: it returns "" and dropped = true, and the caller warns.
func OpaqueHex(raw string) (h string, dropped bool) {
	if len(raw) > MaxOpaque {
		return "", true
	}
	return hex.EncodeToString([]byte(raw)), false
}

// FromHex reverses OpaqueHex.
func FromHex(h string) (string, error) {
	if !IsHex(h) {
		return "", fmt.Errorf("event: %.40q is not lowercase hex", h)
	}
	b, err := hex.DecodeString(h)
	return string(b), err
}

// DecodeData parses raw into the data struct of k and refuses unknown fields.
func DecodeData(k Kind, raw json.RawMessage) (any, error) {
	v, ok := NewData(k)
	if !ok {
		return nil, fmt.Errorf("event: kind %q has no data struct", k)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return nil, fmt.Errorf("event: %s data must be a JSON object", k)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return nil, fmt.Errorf("event: %s data: %w", k, err)
	}
	return v, nil
}

// Validate checks an event before it is written: lowercase ULIDs, identifiers in the
// safe charset, a writable kind, data that parses strictly, and text names from the
// kind's fixed set. Data values are linted by page.Lint.
func Validate(e Event) error {
	if !e.Kind.Writable() {
		if e.Kind.Reserved() {
			return fmt.Errorf("event: kind %q is reserved for a later step", e.Kind)
		}
		return fmt.Errorf("event: unknown kind %q", e.Kind)
	}
	if !ids.Valid(e.ID) {
		return fmt.Errorf("event: id %q is not a lowercase ULID", e.ID)
	}
	if e.Kind.Board() {
		if e.Card != "" || e.Step != "" || e.Run != nil {
			return fmt.Errorf("event: board kind %s has no card, step or run", e.Kind)
		}
	} else if !ids.Valid(e.Card) {
		return fmt.Errorf("event: card %q is not a lowercase ULID", e.Card)
	}
	if e.Kind == CardCreated && e.Card != e.ID {
		return fmt.Errorf("event: card_created %s must carry its own id as card, not %s", e.ID, e.Card)
	}
	if e.Run != nil && !ids.Valid(*e.Run) {
		return fmt.Errorf("event: run %q is not a lowercase ULID", *e.Run)
	}
	if e.TS.IsZero() {
		return fmt.Errorf("event: ts is zero")
	}
	if !slices.Contains([]string{ActorHuman, ActorAgent, ActorEngine}, e.Actor.Kind) {
		return fmt.Errorf("event: actor kind %q is not human, agent or engine", e.Actor.Kind)
	}
	names := []struct{ name, v string }{
		{"actor id", e.Actor.ID}, {"actor machine", e.Actor.Machine}, {"engine", e.Engine}, {"flow", e.Flow},
	}
	if !e.Kind.Board() {
		names = append(names, struct{ name, v string }{"step", e.Step})
	}
	for _, f := range names {
		if !SafeID(f.v) {
			return fmt.Errorf("event: %s %q must match %s", f.name, f.v, safeID)
		}
	}
	if !IsHex(e.Actor.Checkout) {
		return fmt.Errorf("event: actor checkout %q is not lowercase hex", e.Actor.Checkout)
	}
	data, err := DecodeData(e.Kind, e.Data)
	if err != nil {
		return err
	}
	if d, ok := data.(*AllowedData); ok {
		if len(d.Paths) == 0 {
			return fmt.Errorf("event: allowed names no path")
		}
		for _, p := range d.Paths {
			if err := AllowedPath(p); err != nil {
				return fmt.Errorf("event: allowed: %w", err)
			}
		}
	}
	for name := range e.Text {
		if !slices.Contains(TextNames(e.Kind), name) {
			return fmt.Errorf("event: %s has no text section %q (allowed: %v)", e.Kind, name, TextNames(e.Kind))
		}
	}
	return nil
}

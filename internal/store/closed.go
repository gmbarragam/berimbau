package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// ClosedChecker is optional on a Pages: a store that can vouch, cheaply, that the pages
// of one card are still the ones a check described. rows are the card's rows from the
// List already made. Two equal checks, both with ok true, mean the card's pages are the
// same; ok false, or an error, vouches for nothing and the caller reads the pages. A
// store that cannot answer truthfully does not implement it.
//
// A store that is also a Scoper makes its check from the file system alone, from the
// paths of rows and nothing else of them: the caller may then hold no List, and pass rows
// that carry only a Path (the pages an entry was written with).
type ClosedChecker interface {
	ClosedCheck(ctx context.Context, card string, rows []Summary) (check string, ok bool, err error)
}

// ClosedCheckOf is p's check of card, or not ok when p has none.
func ClosedCheckOf(ctx context.Context, p Pages, card string, rows []Summary) (string, bool, error) {
	if c, is := p.(ClosedChecker); is {
		return c.ClosedCheck(ctx, card, rows)
	}
	return "", false, nil
}

// RowsCheck is a check made of nothing but rows: every path, UpdatedAt and Gone.
func RowsCheck(rows []Summary) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s %d %t\n", r.Path, r.UpdatedAt.UnixNano(), r.Gone)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// With is outer with each of the optional interfaces that is not nil.
func With(outer Pages, st Stamper, sc Scoper, ck ClosedChecker) Pages {
	switch {
	case st != nil && sc != nil && ck != nil:
		return struct {
			Pages
			Stamper
			Scoper
			ClosedChecker
		}{outer, st, sc, ck}
	case st != nil && sc != nil:
		return struct {
			Pages
			Stamper
			Scoper
		}{outer, st, sc}
	case st != nil && ck != nil:
		return struct {
			Pages
			Stamper
			ClosedChecker
		}{outer, st, ck}
	case sc != nil && ck != nil:
		return struct {
			Pages
			Scoper
			ClosedChecker
		}{outer, sc, ck}
	case st != nil:
		return struct {
			Pages
			Stamper
		}{outer, st}
	case sc != nil:
		return struct {
			Pages
			Scoper
		}{outer, sc}
	case ck != nil:
		return struct {
			Pages
			ClosedChecker
		}{outer, ck}
	}
	return outer
}

// Package store is berimbau's seam to ai-memory: the page calls berimbau makes, and
// nothing more. Pages are create-only; a page with more than one version was tampered.
package store

import (
	"context"
	"errors"
	"time"
)

var (
	ErrExists        = errors.New("store: page exists") // ai-memory create_only → precondition_failed
	ErrNotFound      = errors.New("store: no such page")
	ErrUnavailable   = errors.New("store: unreachable")              // the board stops advancing; nothing is lost
	ErrUnrecoverable = errors.New("store: first version unreadable") // ai-memory: /history diff too_large
)

// NewPage holds the memory_write_page fields berimbau sets; create_only is implied.
type NewPage struct {
	Path, Body, Kind, Abstract, Tier string
	Tags                             []string
	Pinned                           bool
}

// Summary is a row of GET /pages and GET /recent.
type Summary struct {
	Path, Title, Kind, Tier string
	UpdatedAt               time.Time
	Gone                    bool // Cached: the page is no longer in the store, and is served from the cache
}

// Stamper is optional on a Pages: a store that can tell, without a List, that a List
// would return the rows it returned before.
//
// Stamp returns an opaque value. Two equal values, both with ok true, one read before an
// earlier List and one read now, mean a List now returns that List's rows. ok false or
// an error vouches for nothing: the caller lists. A store that cannot answer cheaply
// and truthfully does not implement it.
type Stamper interface {
	Stamp(ctx context.Context) (stamp string, ok bool, err error)
}

// StampOf is p's Stamp, or not ok when p has none.
func StampOf(ctx context.Context, p Pages) (string, bool, error) {
	if s, is := p.(Stamper); is {
		return s.Stamp(ctx)
	}
	return "", false, nil
}

// Scoper is optional on a Pages: a store that lists part of itself without listing all.
type Scoper interface {
	// ListUnder is List restricted to the pages whose path starts with prefix (a "/"-ended
	// path such as "cards/<id>/" or "board/"): the same rows, in the same order, that List
	// returns for them.
	ListUnder(ctx context.Context, prefix string) ([]Summary, error)
	// Names is the names of the directories directly under prefix ("cards/" gives card
	// ids), sorted, without reading any page. A store may keep a directory that holds no
	// page: Names reads none, and the caller that cares (eventlog's resolveScoped) drops the
	// empty ones with ListUnder.
	Names(ctx context.Context, prefix string) ([]string, error)
}

// ScopeOf is p's Scoper, or not ok when p has none.
func ScopeOf(p Pages) (Scoper, bool) {
	s, ok := p.(Scoper)
	return s, ok
}

// Forward is outer, a wrapper of inner, with inner's Stamp and Scoper when inner has
// them, so the wrapper's own reads are not scoped: a wrapper that changes what List
// returns offers its own Scoper (see Cached). A wrapper that embeds Pages hides the
// optional methods.
func Forward(outer, inner Pages) Pages {
	st, hasStamp := inner.(Stamper)
	sc, hasScope := inner.(Scoper)
	switch {
	case hasStamp && hasScope:
		return struct {
			Pages
			Stamper
			Scoper
		}{outer, st, sc}
	case hasStamp:
		return struct {
			Pages
			Stamper
		}{outer, st}
	case hasScope:
		return struct {
			Pages
			Scoper
		}{outer, sc}
	}
	return outer
}

// Version is what GET /pages/{path} returns. Supersedes != "" means the page has
// more than one version, so it was tampered with. Author is "" for root.
type Version struct {
	ID         string    `json:"id"`
	Path       string    `json:"path"`
	Title      string    `json:"title"`
	Kind       string    `json:"kind"`
	Tier       string    `json:"tier"`
	Body       string    `json:"body"`
	Pinned     bool      `json:"pinned"`
	Supersedes string    `json:"supersedes,omitempty"`
	Author     string    `json:"author,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Pages interface {
	// Create is memory_write_page{create_only:true}. It returns ErrExists when the path is taken.
	Create(ctx context.Context, p NewPage) error
	// List is GET /pages: the latest version of every page, sorted by path.
	List(ctx context.Context) ([]Summary, error)
	// Latest is GET /pages/{path}.
	Latest(ctx context.Context, path string) (Version, error)
	// First returns the oldest version. Call it only when Supersedes != ""; it may
	// return ErrUnrecoverable.
	First(ctx context.Context, path string) (Version, error)
	// Changed is GET /recent: pages updated at or after since, oldest first, one
	// batch per call. The next cursor is "" after the last batch.
	Changed(ctx context.Context, since time.Time, cursor string) ([]Summary, string, error)
}

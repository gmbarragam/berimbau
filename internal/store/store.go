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

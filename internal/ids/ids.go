// Package ids mints the lowercase ULIDs every event, path and CLI line uses.
//
// Lowercase is load-bearing: ai-memory's sanitizer redacts uppercase ULIDs in the
// 01KEAA window: its Meta-token pattern is EAA plus 20 or more letters and digits.
// The window opened 2026-01-06 18:44:32 to 19:02:00 UTC and comes back every 397.7
// days (01MEAA on 2027-02-08).
package ids

import (
	"crypto/rand"
	"fmt"
	"io"
	mrand "math/rand"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

type Clock interface {
	Now() time.Time
}

type IDGen interface {
	// New returns a lowercase ULID strictly greater than after ("" means no bound).
	New(after string) string
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func System() Clock { return systemClock{} }

var lowerULID = regexp.MustCompile(`^[0-7][0-9a-hjkmnp-tv-z]{25}$`)

// Valid reports whether s is a ULID in the lowercase form berimbau writes.
func Valid(s string) bool { return lowerULID.MatchString(s) }

// Time is the millisecond an id was minted at, by its writer's clock.
func Time(id string) (time.Time, error) {
	u, err := ulid.ParseStrict(id)
	if err != nil {
		return time.Time{}, fmt.Errorf("ids: %q: %w", id, err)
	}
	return ulid.Time(u.Time()), nil
}

// Last is the greatest id that can be minted at t's millisecond: every id minted
// later sorts above it.
func Last(t time.Time) string {
	var u ulid.ULID
	if err := u.SetTime(ulid.Timestamp(t)); err != nil {
		panic(fmt.Sprintf("ids: Last(%s): %v", t, err))
	}
	for i := 6; i < len(u); i++ {
		u[i] = 0xff
	}
	return strings.ToLower(u.String())
}

// Gen is the IDGen. When the clock is at or behind after's millisecond, the new id
// takes after's time plus one millisecond, so one card's events sort causally across
// processes with skewed clocks.
type Gen struct {
	clock   Clock
	mu      sync.Mutex
	entropy io.Reader
	proc    *minted // nil but for New: then every id sorts after the last this process minted
}

// minted is the last id this process minted with New's generators. Two generators on
// the real clock that mint in one millisecond otherwise sort at random, and two
// commands in one process (serve's ticks, a test's commands) each open their own.
type minted struct {
	mu   sync.Mutex
	last ulid.ULID
}

var process minted

// after returns id, or the id just above the last one minted when id is not above it.
func (m *minted) after(id ulid.ULID) ulid.ULID {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id.Compare(m.last) <= 0 {
		id = m.last
		for i := len(id) - 1; i >= 0; i-- { // +1 on the 128 bits, the time included
			id[i]++
			if id[i] != 0 {
				break
			}
		}
	}
	m.last = id
	return id
}

func NewGen(clock Clock, entropy io.Reader) *Gen {
	return &Gen{clock: clock, entropy: entropy}
}

// New is the generator on the real clock. Every id it mints sorts after every id
// minted before it in this process, by any generator New returned.
func New() *Gen { return &Gen{clock: System(), entropy: rand.Reader, proc: &process} }

// NewSeeded is the deterministic IDGen for tests.
func NewSeeded(clock Clock, seed int64) *Gen {
	return NewGen(clock, mrand.New(mrand.NewSource(seed)))
}

func (g *Gen) New(after string) string {
	ms := ulid.Timestamp(g.clock.Now())
	if after != "" {
		prev, err := ulid.ParseStrict(after)
		if err != nil {
			panic(fmt.Sprintf("ids: New after %q: %v", after, err))
		}
		if ms <= prev.Time() {
			ms = prev.Time() + 1
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id, err := ulid.New(ms, g.entropy)
	if err != nil {
		panic(fmt.Sprintf("ids: %v", err))
	}
	if g.proc != nil {
		id = g.proc.after(id)
	}
	return strings.ToLower(id.String())
}

// FakeClock is a settable Clock for tests.
type FakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func NewFakeClock(t time.Time) *FakeClock { return &FakeClock{t: t} }

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

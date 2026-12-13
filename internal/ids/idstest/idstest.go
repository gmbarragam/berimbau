// Package idstest is the test support of package ids.
package idstest

import (
	mrand "math/rand"
	"sync"
	"time"

	"berimbau/internal/ids"
)

// NewSeeded is the deterministic IDGen for tests.
func NewSeeded(clock ids.Clock, seed int64) *ids.Gen {
	return ids.NewGen(clock, mrand.New(mrand.NewSource(seed)))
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

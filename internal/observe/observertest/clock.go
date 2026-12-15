package observertest

import (
	"sync"
	"time"
)

type FakeClock struct {
	mu   sync.Mutex
	mono time.Duration
	wall int64
}

func NewFakeClock(wallMS int64) *FakeClock {
	return &FakeClock{wall: wallMS}
}

func (c *FakeClock) Monotonic() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *FakeClock) WallMS() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mono += d
	c.wall += d.Milliseconds()
}

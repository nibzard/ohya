package observe

import (
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu   sync.Mutex
	mono time.Duration
	wall int64
}

func newFakeClock(wallMS int64) *fakeClock {
	return &fakeClock{wall: wallMS}
}

func (c *fakeClock) Monotonic() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *fakeClock) WallMS() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mono += d
	c.wall += d.Milliseconds()
}

func (c *fakeClock) SetWallMS(ms int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = ms
}

func TestFakeClockAdvancesIndependently(t *testing.T) {
	clock := newFakeClock(1794837600000)
	if clock.Monotonic() != 0 || clock.WallMS() != 1794837600000 {
		t.Fatalf("fake clock must start at zero monotonic and the given wall time")
	}
	clock.Advance(1500 * time.Millisecond)
	if clock.Monotonic() != 1500*time.Millisecond {
		t.Errorf("monotonic = %v", clock.Monotonic())
	}
	if clock.WallMS() != 1794837601500 {
		t.Errorf("wall = %d", clock.WallMS())
	}
	clock.SetWallMS(1794830000000)
	if clock.Monotonic() != 1500*time.Millisecond {
		t.Errorf("a wall change must not move monotonic time: %v", clock.Monotonic())
	}
}

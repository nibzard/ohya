package observe

import (
	"time"
)

type Clock interface {
	Monotonic() time.Duration
	WallMS() int64
}

type SystemClock struct {
	start time.Time
}

func NewSystemClock() *SystemClock {
	return &SystemClock{start: time.Now()}
}

func (c *SystemClock) Monotonic() time.Duration { return time.Since(c.start) }

func (c *SystemClock) WallMS() int64 { return time.Now().UnixMilli() }

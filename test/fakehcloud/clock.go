package fakehcloud

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
)

// Clock is a manual clock: Sleep returns at once, moves Now forward by the
// duration and records it.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

// NewClock returns a Clock that starts at start.
func NewClock(start time.Time) *Clock {
	return &Clock{now: start}
}

// Now returns the current time of the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

// Sleep moves the clock forward by duration, unless ctx is done.
func (c *Clock) Sleep(ctx context.Context, duration time.Duration) error {
	err := ctx.Err()
	if err != nil {
		return errors.Wrap(err, "sleep interrupted")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(duration)
	c.sleeps = append(c.sleeps, duration)

	return nil
}

// Advance moves the clock forward by duration without recording a sleep.
func (c *Clock) Advance(duration time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(duration)
}

// Sleeps returns every duration Sleep was called with, in order.
func (c *Clock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.sleeps)
}

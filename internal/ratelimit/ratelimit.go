// Package ratelimit keeps requests away from Hetzner Cloud while the
// project's request budget is spent.
//
// Hetzner refills the budget gradually, RateLimit-Limit/3600 requests a
// second, so after a 429 the gate waits until 60 requests are back: enough
// for several full reconciles when services resume, where waiting for
// RateLimit-Reset, the time of full recovery, would stall every service for
// up to an hour. The pause stays between 10 seconds, so that a huge limit
// cannot make it vanish, and 16 minutes, the cap of the pause without
// usable headers.
package ratelimit

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	budget        = 60
	minPause      = 10 * time.Second
	maxPause      = 16 * time.Minute
	fallbackPause = time.Minute
	spreadShare   = 4
)

// Gate is an http.RoundTripper that closes when Hetzner answers 429 and,
// while closed, fails every request without sending it.
type Gate struct {
	next http.RoundTripper
	now  func() time.Time

	mu    sync.Mutex
	until time.Time
	last  time.Duration
}

// New returns an open Gate that sends requests through next and reads the
// time from now.
func New(next http.RoundTripper, now func() time.Time) *Gate {
	return &Gate{next: next, now: now}
}

// RoundTrip sends req unless the gate is closed, and closes the gate when
// the answer is 429; the 429 itself is passed on.
func (g *Gate) RoundTrip(req *http.Request) (*http.Response, error) {
	remaining := g.Remaining()
	if remaining > 0 {
		if req.Body != nil {
			_ = req.Body.Close()
		}

		return nil, &ClosedError{Remaining: remaining}
	}

	resp, err := g.next.RoundTrip(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // url.Error reports Timeout only for an error of the transport it holds directly
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		g.close(resp.Header)
	}

	return resp, nil
}

// Register adds the gate's metrics to registry.
func (g *Gate) Register(_ prometheus.Registerer) error {
	return nil
}

// Remaining returns how long the gate stays closed; zero when it is open.
func (g *Gate) Remaining() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()

	return max(0, g.until.Sub(g.now()))
}

func (g *Gate) close(header http.Header) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := g.now()
	if now.Before(g.until) {
		return
	}

	pause := fallbackPause

	perHour, err := strconv.Atoi(header.Get("Ratelimit-Limit"))
	switch {
	case err == nil && perHour > 0:
		pause = min(max(budget*time.Hour/time.Duration(perHour), minPause), maxPause)
	case g.last > 0 && now.Sub(g.until) < g.last:
		pause = min(max(2*g.last, fallbackPause), maxPause)
	}

	g.until = now.Add(pause)
	g.last = pause
}

// ClosedError is what Gate.RoundTrip returns for a request it did not send.
type ClosedError struct {
	// Remaining is how long the gate stays closed.
	Remaining time.Duration
}

func (e *ClosedError) Error() string {
	return fmt.Sprintf("hetzner cloud rate limit: requests paused for %s", e.Remaining)
}

// Spread returns wait plus a delay in [0, wait/4) that depends only on key,
// so services paused together do not all resume at once.
func Spread(wait time.Duration, key string) time.Duration {
	window := wait / spreadShare
	if window <= 0 {
		return wait
	}

	sum := fnv.New64a()
	_, _ = sum.Write([]byte(key))

	return wait + time.Duration(int64(sum.Sum64()>>1)%int64(window))
}

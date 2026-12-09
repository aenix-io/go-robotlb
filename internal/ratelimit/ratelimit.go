// Package ratelimit keeps requests away from Hetzner Cloud while the
// project's request budget is spent.
package ratelimit

import (
	"fmt"
	"net/http"
	"time"
)

// Gate is an http.RoundTripper that closes when Hetzner answers 429 and,
// while closed, fails every request without sending it. The pause it stays
// closed for comes from the RateLimit-Limit header: Hetzner refills the
// budget at Limit/3600 requests a second, and the gate waits until a fixed
// number of requests is back.
type Gate struct {
	next http.RoundTripper
	now  func() time.Time
}

// New returns an open Gate that sends requests through next and reads the
// time from now.
func New(next http.RoundTripper, now func() time.Time) *Gate {
	return &Gate{next: next, now: now}
}

// RoundTrip is a stub that sends every request.
func (g *Gate) RoundTrip(req *http.Request) (*http.Response, error) {
	return g.next.RoundTrip(req) //nolint:wrapcheck // the stub passes the transport's error through
}

// Remaining is a stub that reports the gate open.
func (*Gate) Remaining() time.Duration {
	return 0
}

// ClosedError is what Gate.RoundTrip returns for a request it did not send.
type ClosedError struct {
	// Remaining is how long the gate stays closed.
	Remaining time.Duration
}

func (e *ClosedError) Error() string {
	return fmt.Sprintf("hetzner cloud rate limit: requests paused for %s", e.Remaining)
}

// Spread is a stub that adds no delay.
//
//nolint:revive // the stub keeps the parameter names its implementation documents and uses
func Spread(wait time.Duration, key string) time.Duration {
	return wait
}

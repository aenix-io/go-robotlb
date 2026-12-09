package hetzner

import (
	"time"

	"github.com/cockroachdb/errors"
)

// Error classes the controller tells apart with errors.Is.
var (
	// ErrRateLimited marks a call that did not reach Hetzner because the
	// project's request budget is spent; RetryAfter tells how long to wait.
	ErrRateLimited = errors.New("hetzner cloud rate limit reached")
	// ErrForeignBalancer marks a balancer under the wanted name that is
	// labelled for another service; ForeignOwner tells which.
	ErrForeignBalancer = errors.New("load balancer belongs to another service")
	// ErrUnrecognisedBalancer marks an unlabelled balancer under the wanted
	// name that does not look like one of this service's.
	ErrUnrecognisedBalancer = errors.New("unlabelled load balancer is not recognised as this service's")
	// ErrBalancerUnrecognisableWithoutNodes marks an unlabelled balancer under
	// the wanted name while the service has no target nodes to compare its
	// targets with.
	ErrBalancerUnrecognisableWithoutNodes = errors.New("unlabelled load balancer cannot be recognised before the service has nodes")
)

// NewRateLimitedError returns an error marked ErrRateLimited that carries
// the pause before the next call may go out.
func NewRateLimitedError(pause time.Duration) error {
	return ErrNotImplemented
}

// RetryAfter returns the pause a rate limited error carries, through any
// wrapping.
func RetryAfter(err error) (time.Duration, bool) {
	return 0, false
}

// NewForeignBalancerError returns an error marked ErrForeignBalancer for the
// balancer name that is labelled for the service with UID owner.
func NewForeignBalancerError(name, owner string) error {
	return ErrNotImplemented
}

// ForeignOwner returns the owner UID a foreign balancer error carries,
// through any wrapping.
func ForeignOwner(err error) (string, bool) {
	return "", false
}

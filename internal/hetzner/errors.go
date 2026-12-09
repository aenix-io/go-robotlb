package hetzner

import (
	"fmt"
	"time"

	"github.com/cockroachdb/errors"
)

// Error classes the controller tells apart with errors.Is.
var (
	// ErrRateLimited marks a call Hetzner answered 429, or one the rate
	// limit gate kept back while the project's request budget refills;
	// RetryAfter tells how long to wait.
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

type rateLimitedError struct {
	pause time.Duration
}

func (e *rateLimitedError) Error() string {
	return fmt.Sprintf("hetzner cloud rate limit reached, next call in %s", e.pause)
}

type foreignBalancerError struct {
	name, owner string
}

func (e *foreignBalancerError) Error() string {
	return fmt.Sprintf("load balancer %q is labelled for the service with UID %s", e.name, e.owner)
}

// NewRateLimitedError returns an error marked ErrRateLimited that carries
// the pause before the next call may go out.
func NewRateLimitedError(pause time.Duration) error {
	return errors.Mark(&rateLimitedError{pause: pause}, ErrRateLimited)
}

// RetryAfter returns the pause a rate limited error carries, through any
// wrapping.
func RetryAfter(err error) (time.Duration, bool) {
	var limited *rateLimitedError
	if !errors.As(err, &limited) {
		return 0, false
	}

	return limited.pause, true
}

// NewForeignBalancerError returns an error marked ErrForeignBalancer for the
// balancer name that is labelled for the service with UID owner.
func NewForeignBalancerError(name, owner string) error {
	return errors.Mark(&foreignBalancerError{name: name, owner: owner}, ErrForeignBalancer)
}

// ForeignOwner returns the owner UID a foreign balancer error carries,
// through any wrapping.
func ForeignOwner(err error) (string, bool) {
	var foreign *foreignBalancerError
	if !errors.As(err, &foreign) {
		return "", false
	}

	return foreign.owner, true
}

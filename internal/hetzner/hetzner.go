// Package hetzner manages the Hetzner Cloud load balancers of services.
package hetzner

import (
	"context"
	"log/slog"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// OwnerLabel is the Hetzner label every managed balancer carries: the UID of
// the service it serves.
const OwnerLabel = "robotlb/service-uid"

// ErrNotImplemented is returned by the stub Client until the Hetzner layer
// lands.
var ErrNotImplemented = errors.New("not implemented")

// ErrUnknownAlgorithm is returned by ParseAlgorithm for a value it does not
// accept.
var ErrUnknownAlgorithm = errors.New("unknown load balancer algorithm")

// Algorithm is how a balancer spreads connections over its targets.
type Algorithm string

const (
	// AlgorithmRoundRobin hands connections to the targets in turn.
	AlgorithmRoundRobin Algorithm = "round-robin"
	// AlgorithmLeastConnections hands a connection to the target with the
	// fewest open ones.
	AlgorithmLeastConnections Algorithm = "least-connections"
)

// Health check limits of the Hetzner Cloud API. Settings and annotations are
// checked against them before anything reaches the API.
const (
	MinHealthCheckInterval = 3 * time.Second
	MaxHealthCheckInterval = 60 * time.Second
	MinHealthCheckTimeout  = 1 * time.Second
	MaxHealthCheckTimeout  = 60 * time.Second
	MinHealthCheckRetries  = 1
	MaxHealthCheckRetries  = 5
)

// HealthCheckProtocol is how a balancer service checks its targets.
type HealthCheckProtocol string

const (
	// HealthCheckTCP opens a TCP connection to the port.
	HealthCheckTCP HealthCheckProtocol = "tcp"
	// HealthCheckHTTP expects a 2xx or 3xx answer to a GET of the path.
	HealthCheckHTTP HealthCheckProtocol = "http"
)

// HealthCheck is the health check of one balancer service.
type HealthCheck struct {
	Protocol HealthCheckProtocol
	Port     int
	// Path is the HTTP path; empty for TCP.
	Path     string
	Interval time.Duration
	Timeout  time.Duration
	Retries  int
}

// Service is one TCP port a balancer listens on and the node port it
// forwards to.
type Service struct {
	ListenPort      int
	DestinationPort int
	ProxyProtocol   bool
	HealthCheck     HealthCheck
}

// Spec is the balancer a service should have.
type Spec struct {
	// ServiceUID is what the balancer is found by and labelled with.
	ServiceUID string
	// Name is used only to create the balancer and to adopt an unlabelled
	// one; an existing balancer is never renamed.
	Name string
	// LegacyName is an older name an unlabelled balancer of the service may
	// carry and be adopted under; empty when there is none.
	LegacyName string
	// Location is used only to create the balancer.
	Location  string
	Type      string
	Algorithm Algorithm
	// Network is the private network the balancer is attached to; empty
	// means none.
	Network string
	// PrivateIP is the balancer's address in Network; empty lets Hetzner
	// pick one.
	PrivateIP string
	Services  []Service
	// Targets are the IP targets, already planned: sorted, deduplicated and
	// cut to the limit of Type.
	Targets []string
}

// Balancer is a load balancer as the service status needs it.
type Balancer struct {
	ID   int64
	Name string
	IPv4 string
	IPv6 string
}

// Result is the outcome of a Reconcile that converged the balancer.
type Result struct {
	Balancer Balancer
	// TargetsMissing is set when Hetzner refused some targets for a reason
	// other than the rate limit; the rest of the balancer converged.
	TargetsMissing bool
}

// Balancers is the Hetzner Cloud side of the controller.
type Balancers interface {
	// Reconcile finds the balancer labelled with spec.ServiceUID, or adopts
	// an unlabelled one under spec.LegacyName or spec.Name, or creates one,
	// and converges its algorithm, type, network, services and targets on
	// spec, in that order.
	Reconcile(ctx context.Context, spec *Spec) (Result, error)
	// Release deletes every balancer labelled with serviceUID. It never
	// looks a balancer up by name.
	Release(ctx context.Context, serviceUID string) error
	// MaxTargets returns how many targets a balancer of lbType holds.
	MaxTargets(ctx context.Context, lbType string) (int, error)
}

// Clock is the time source of a Client: the rate limit gate reads Now, and
// the retries of temporary errors wait with Sleep.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// Option configures a Client.
type Option func(*options)

type options struct {
	endpoint    string
	version     string
	clock       Clock
	logger      *slog.Logger
	pollBackoff hcloud.BackoffFunc
}

// WithEndpoint sends the requests to endpoint instead of the Hetzner Cloud
// API.
func WithEndpoint(endpoint string) Option {
	return func(o *options) { o.endpoint = endpoint }
}

// WithVersion reports version in the User-Agent of every request.
func WithVersion(version string) Option {
	return func(o *options) { o.version = version }
}

// WithClock replaces the wall clock.
func WithClock(clock Clock) Option {
	return func(o *options) { o.clock = clock }
}

// WithLogger logs to logger instead of slog.Default().
func WithLogger(logger *slog.Logger) Option {
	return func(o *options) { o.logger = logger }
}

// Client implements Balancers with hcloud-go.
type Client struct {
	options options
}

var _ Balancers = (*Client)(nil)

// New returns a Client that calls Hetzner Cloud with token.
//
//nolint:revive // the stub keeps the parameter name its implementation uses
func New(token string, opts ...Option) *Client {
	client := &Client{}
	for _, opt := range opts {
		opt(&client.options)
	}

	return client
}

// Reconcile is a stub.
func (*Client) Reconcile(context.Context, *Spec) (Result, error) {
	return Result{}, ErrNotImplemented
}

// Release is a stub.
func (*Client) Release(context.Context, string) error {
	return ErrNotImplemented
}

// MaxTargets is a stub.
func (*Client) MaxTargets(context.Context, string) (int, error) {
	return 0, ErrNotImplemented
}

// ParseAlgorithm parses an algorithm setting or annotation: round-robin or
// least-connections.
func ParseAlgorithm(value string) (Algorithm, error) {
	switch algorithm := Algorithm(value); algorithm {
	case AlgorithmRoundRobin, AlgorithmLeastConnections:
		return algorithm, nil
	}

	return "", errors.Wrapf(ErrUnknownAlgorithm, "%q, want %s or %s", value, AlgorithmRoundRobin, AlgorithmLeastConnections)
}

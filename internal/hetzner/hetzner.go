// Package hetzner manages the Hetzner Cloud load balancers of services.
package hetzner

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/aenix-io/go-robotlb/internal/ratelimit"
)

// OwnerLabel is the Hetzner label every managed balancer carries: the UID of
// the service it serves.
const OwnerLabel = "robotlb/service-uid"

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
	// MaxCheckPath, MaxCheckDomain and MaxStatusCodes bound the HTTP side of
	// a health check.
	MaxCheckPath   = 256
	MaxCheckDomain = 128
	MaxStatusCodes = 20
)

// Sticky session limits of the Hetzner Cloud API.
const (
	MinCookieLifetime = 30 * time.Second
	MaxCookieLifetime = 24 * time.Hour
	MaxCookieName     = 100
)

// HealthCheckProtocol is how a balancer service checks its targets.
type HealthCheckProtocol string

const (
	// HealthCheckTCP opens a TCP connection to the port.
	HealthCheckTCP HealthCheckProtocol = "tcp"
	// HealthCheckHTTP expects an accepted answer to a GET of the path, by
	// default a 2xx or 3xx one.
	HealthCheckHTTP HealthCheckProtocol = "http"
)

// HealthCheck is the health check of one balancer service. An HTTPS check
// is an HTTP one with TLS, as the API has it.
type HealthCheck struct {
	Protocol HealthCheckProtocol
	Port     int
	// Path is the HTTP path; empty for TCP.
	Path string
	// HTTP is what else an HTTP check sends and accepts; nil is the API's
	// defaults.
	HTTP     *HTTPCheck
	Interval time.Duration
	Timeout  time.Duration
	Retries  int
}

// HTTPCheck is the HTTP side of a health check.
type HTTPCheck struct {
	// Domain is the Host header; empty sends none.
	Domain string
	// StatusCodes are the answers that pass; empty is 2?? and 3??.
	StatusCodes []string
	// TLS makes the check speak HTTPS.
	TLS bool
}

// ServiceProtocol is what a balancer service speaks to clients.
type ServiceProtocol string

const (
	// ServiceTCP forwards TCP connections; the empty protocol is TCP too.
	ServiceTCP ServiceProtocol = "tcp"
	// ServiceHTTP balances HTTP requests.
	ServiceHTTP ServiceProtocol = "http"
	// ServiceHTTPS terminates TLS and balances HTTP requests.
	ServiceHTTPS ServiceProtocol = "https"
)

// Service is one port a balancer listens on and the node port it forwards
// to.
type Service struct {
	// Protocol is empty or tcp for TCP.
	Protocol        ServiceProtocol
	ListenPort      int
	DestinationPort int
	ProxyProtocol   bool
	// HTTP holds the options of an http or https service.
	HTTP        *HTTPOptions
	HealthCheck HealthCheck
}

// HTTPOptions are the options of an http or https service.
type HTTPOptions struct {
	// Certificates are the IDs or names of the certificates an https
	// service terminates TLS with; without any it uses the managed
	// certificate for Spec.ManagedCertificateDomains.
	Certificates []string
	// RedirectHTTP makes an https service redirect HTTP on port 80.
	RedirectHTTP   bool
	StickySessions bool
	// CookieName is the sticky session cookie; empty is HCLBSTICKY.
	CookieName string
	// CookieLifetime is how long the cookie lives; zero is 300 seconds.
	CookieLifetime time.Duration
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
	Location string
	// NetworkZone is used only to create the balancer, when Location is
	// empty.
	NetworkZone string
	// PrimaryIPv4 and PrimaryIPv6 are the IDs or names of the Primary IPs a
	// new balancer takes; an existing one keeps its addresses.
	PrimaryIPv4 string
	PrimaryIPv6 string
	// IPv4RDNS and IPv6RDNS are the reverse DNS of the public addresses;
	// empty leaves it as it is.
	IPv4RDNS string
	IPv6RDNS string
	// ManagedCertificateDomains are the domains of the managed certificate
	// of https services without certificates of their own.
	ManagedCertificateDomains []string
	Type                      string
	Algorithm                 Algorithm
	// PublicInterface is whether the balancer has a public interface;
	// without one it needs Network.
	PublicInterface bool
	// Network is the private network the balancer is attached to; empty
	// means none. Without Location, NetworkZone or a Primary IP, its zone
	// places a new balancer when every subnet of it is in one zone.
	Network string
	// PrivateIP is the balancer's address in Network; empty lets Hetzner
	// pick one.
	PrivateIP string
	// Services are the listeners, one per ListenPort.
	Services []Service
	// Targets are the IP targets, already planned: sorted, deduplicated and
	// cut to the limit of Type. Reconcile cuts them again to the places the
	// balancer's server and label selector targets leave.
	Targets []string
}

// Balancer is a load balancer as the service status needs it.
type Balancer struct {
	ID   int64
	Name string
	// IPv4 and IPv6 are the public addresses; empty while the public
	// interface is off.
	IPv4 string
	IPv6 string
	// PrivateIP is the balancer's address in the wanted network; empty when
	// it is not attached to it, or when the network could not be looked up.
	PrivateIP string
}

// Result is the outcome of a Reconcile. When converging the balancer
// fails, Balancer is still set.
type Result struct {
	Balancer Balancer
	// TargetsRefused is how many targets Hetzner rejected for good, with
	// an API error that is neither temporary nor the rate limit; the rest
	// of the balancer converged.
	TargetsRefused int
	// TargetsDropped is how many of the wanted IP targets the limit of the
	// balancer type left out.
	TargetsDropped int
	// ServicesDropped are the listen ports of the spec the service limit of
	// the balancer type left out, and MaxServices is that limit.
	ServicesDropped []int
	MaxServices     int
	// PrimaryIPsNotApplied are the Primary IPs of the spec, as it names
	// them, that the existing balancer does not have, those that do not
	// exist included.
	PrimaryIPsNotApplied []string
	// CertificatePending is set while the managed certificate is not
	// issued; the https services that need it wait.
	CertificatePending bool
	// CertificateFailed is Hetzner's reason when the managed certificate
	// cannot be issued: its issuance failed, or Hetzner refused to create
	// it or to retry the issuance. The same refusal gives the same reason.
	CertificateFailed string
	// CertificatesInUse are the superseded managed certificates of the
	// service that something else still uses, so the reconcile kept them.
	CertificatesInUse []CertificateInUse
}

// ReleaseResult is the outcome of a Release.
type ReleaseResult struct {
	// CertificatesInUse are the managed certificates of the service that
	// something else still uses; they stay.
	CertificatesInUse []CertificateInUse
}

// CertificateInUse is a managed certificate of the service that was not
// deleted because something still uses it.
type CertificateInUse struct {
	Name string
	// UsedBy lists the users Hetzner reports, each as its type and ID,
	// such as "load_balancer 42"; it is empty when Hetzner refused the
	// delete without naming them.
	UsedBy []string
}

// Balancers is the Hetzner Cloud side of the controller. Its calls wait
// for every action they start, ctx bounding the wait, except the issuance
// of a managed certificate, which Reconcile reports in Result instead.
type Balancers interface {
	// Reconcile looks up the network, Primary IPs and certificates of spec,
	// finds the balancer labelled with spec.ServiceUID, or adopts an
	// unlabelled one under spec.LegacyName or spec.Name, or creates one,
	// and converges its algorithm, type, network with its public interface,
	// managed certificate, services, targets and reverse DNS on spec, in
	// that order. Then it deletes the service's managed certificates that
	// nothing uses and the spec no longer asks for.
	Reconcile(ctx context.Context, spec *Spec) (Result, error)
	// Release deletes every balancer labelled with serviceUID, then every
	// managed certificate labelled with it that nothing else uses. It
	// never looks anything up by name. Before it deletes anything it hands
	// beforeDelete every address of those balancers, public and private;
	// when beforeDelete fails it deletes nothing.
	Release(ctx context.Context, serviceUID string, beforeDelete func(addresses []string) error) (ReleaseResult, error)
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
	metrics     prometheus.Registerer
	pollBackoff hcloud.BackoffFunc
	// requestTimeout bounds each request to Hetzner Cloud, its answer
	// included.
	requestTimeout time.Duration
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

// WithMetrics counts the requests, their durations and those in flight in
// registry, and exports the rate limit there.
func WithMetrics(registry prometheus.Registerer) Option {
	return func(o *options) { o.metrics = registry }
}

// Client implements Balancers with hcloud-go.
type Client struct {
	api    *hcloud.Client
	gate   *ratelimit.Gate
	clock  Clock
	logger *slog.Logger

	mu    sync.Mutex
	types map[string]*hcloud.LoadBalancerType

	// adoption holds one token, taken across looking a balancer up by name
	// and adopting it, so that two services never both adopt one balancer.
	adoption chan struct{}
}

var _ Balancers = (*Client)(nil)

// settingsOf returns the defaults with opts applied.
func settingsOf(opts []Option) options {
	settings := options{
		clock:  wallClock{},
		logger: slog.Default(),
		pollBackoff: hcloud.ExponentialBackoffWithOpts(hcloud.ExponentialBackoffOpts{
			Base:       firstPoll,
			Multiplier: 2,
			Cap:        longestPoll,
		}),
		requestTimeout: requestTimeout,
	}
	for _, opt := range opts {
		opt(&settings)
	}

	return settings
}

const (
	application    = "go-robotlb"
	requestTimeout = 30 * time.Second
	firstPoll      = time.Second
	longestPoll    = 10 * time.Second
)

// New returns a Client that calls Hetzner Cloud with token. Every request
// goes through one rate limit gate; hcloud-go's own retries are off, the
// Client retries temporary errors itself. With WithMetrics the gate's
// metrics go to that registry; when it cannot take them, New logs that and
// the Client works without them.
func New(token string, opts ...Option) *Client {
	settings := settingsOf(opts)

	gate := ratelimit.New(http.DefaultTransport, settings.clock.Now)
	clientOpts := []hcloud.ClientOption{
		hcloud.WithToken(token),
		hcloud.WithApplication(application, settings.version),
		hcloud.WithHTTPClient(&http.Client{Transport: gate, Timeout: settings.requestTimeout}),
		hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: settings.pollBackoff}),
	}

	if settings.endpoint != "" {
		clientOpts = append(clientOpts, hcloud.WithEndpoint(settings.endpoint))
	}

	if settings.metrics != nil {
		clientOpts = append(clientOpts, hcloud.WithInstrumentation(settings.metrics))

		// Two clients in one process may share a registry; the second one
		// works without its own rate limit metrics.
		err := gate.Register(settings.metrics)
		if err != nil {
			settings.logger.Warn("rate limit metrics are not exported", "error", err)
		}
	}

	return &Client{
		api:      hcloud.NewClient(clientOpts...),
		gate:     gate,
		clock:    settings.clock,
		logger:   settings.logger,
		types:    map[string]*hcloud.LoadBalancerType{},
		adoption: make(chan struct{}, 1),
	}
}

// Reconcile finds, adopts or creates the balancer of spec.ServiceUID and
// converges it on spec.
func (c *Client) Reconcile(ctx context.Context, spec *Spec) (Result, error) {
	err := check(spec)
	if err != nil {
		return Result{}, err
	}

	found, err := c.lookUp(ctx, spec)
	if err != nil {
		return Result{}, err
	}

	balancer, err := c.obtain(ctx, spec, found)
	if err != nil {
		return Result{}, err
	}

	var result Result

	err = c.converge(ctx, balancer, spec, found, &result)
	result.Balancer = summary(balancer, found.network)

	return result, err
}

// Release deletes every balancer labelled with serviceUID, then the
// managed certificates labelled with it that nothing else uses, and
// returns the others in the result. It tries each balancer and returns
// the errors of those it could not delete, except that the rate limit
// stops it at once.
func (c *Client) Release(ctx context.Context, serviceUID string, beforeDelete func(addresses []string) error) (ReleaseResult, error) {
	balancers, err := c.owned(ctx, serviceUID)
	if err != nil {
		return ReleaseResult{}, err
	}

	if beforeDelete != nil {
		err = beforeDelete(addresses(balancers))
		if err != nil {
			return ReleaseResult{}, err
		}
	}

	var failed []error

	for _, balancer := range balancers {
		what := "delete load balancer " + quote(balancer.Name)

		result, err := fetch(ctx, c, what, func() (hcloud.LoadBalancerDeleteResult, *hcloud.Response, error) {
			return c.api.LoadBalancer.DeleteWithResult(ctx, balancer)
		})
		if err == nil {
			err = c.wait(ctx, what, result.Action)
		}

		if errors.Is(err, ErrRateLimited) {
			return ReleaseResult{}, err
		}

		if err != nil {
			failed = append(failed, err)
		}
	}

	if len(failed) > 0 {
		return ReleaseResult{}, errors.Join(failed...)
	}

	certificates, err := c.managedCertificates(ctx, serviceUID)
	if err != nil {
		return ReleaseResult{}, err
	}

	// The service's balancers are gone, so every user is someone else.
	inUse, err := c.deleteFree(ctx, certificates, 0)

	return ReleaseResult{CertificatesInUse: inUse}, err
}

// MaxTargets returns how many targets a balancer of lbType holds.
func (c *Client) MaxTargets(ctx context.Context, lbType string) (int, error) {
	found, err := c.typeNamed(ctx, lbType)
	if err != nil {
		return 0, err
	}

	return found.MaxTargets, nil
}

// typeNamed looks up the balancer type called name. Types do not change, so
// the answer is kept for the life of the Client.
func (c *Client) typeNamed(ctx context.Context, name string) (*hcloud.LoadBalancerType, error) {
	c.mu.Lock()
	known := c.types[name]
	c.mu.Unlock()

	if known != nil {
		return known, nil
	}

	found, err := fetch(ctx, c, "look up load balancer type "+quote(name), func() (*hcloud.LoadBalancerType, *hcloud.Response, error) {
		return c.api.LoadBalancerType.GetByName(ctx, name)
	})
	if err != nil {
		return nil, err
	}

	if found == nil {
		return nil, errors.Errorf("load balancer type %q does not exist", name)
	}

	c.mu.Lock()
	c.types[name] = found
	c.mu.Unlock()

	return found, nil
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

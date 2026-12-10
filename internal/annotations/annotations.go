// Package annotations turns a Service and the configured defaults into the
// balancer settings, targets mode and listeners the controller acts on.
package annotations

import (
	"net/netip"
	"strconv"
	"time"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/targets"
)

// Prefix starts every annotation key the controller reads.
const Prefix = "robotlb/"

// Annotation keys. An annotation always wins over the configured default.
const (
	Balancer      = Prefix + "balancer"
	NodeSelector  = Prefix + "node-selector"
	CheckInterval = Prefix + "lb-check-interval"
	Timeout       = Prefix + "lb-timeout"
	Retries       = Prefix + "lb-retries"
	ProxyMode     = Prefix + "lb-proxy-mode"
	Network       = Prefix + "lb-network"
	PrivateIP     = Prefix + "lb-private-ip"
	Location      = Prefix + "lb-location"
	BalancerType  = Prefix + "balancer-type"
	Algorithm     = Prefix + "lb-algorithm"
	IPMode        = Prefix + "ip-mode"
	// PublicInterface "false" asks for a balancer reachable only through its
	// private network.
	PublicInterface = Prefix + "lb-public-interface"
	// Paused "true" asks the controller to leave the service alone.
	Paused      = Prefix + "paused"
	PrimaryIPv4 = Prefix + "lb-primary-ipv4"
	PrimaryIPv6 = Prefix + "lb-primary-ipv6"
	IPv4RDNS    = Prefix + "lb-ipv4-rdns"
	IPv6RDNS    = Prefix + "lb-ipv6-rdns"
	// ListenerProtocol applies to every exposed port.
	ListenerProtocol              = Prefix + "lb-protocol"
	HTTPCertificates              = Prefix + "http-certificates"
	HTTPManagedCertificateDomains = Prefix + "http-managed-certificate-domains"
	HTTPRedirectHTTP              = Prefix + "http-redirect-http"
	HTTPStickySessions            = Prefix + "http-sticky-sessions"
	HTTPCookieName                = Prefix + "http-cookie-name"
	HTTPCookieLifetime            = Prefix + "http-cookie-lifetime"
	// CheckProtocol replaces the automatic health check with one of each
	// listener's node port over the protocol it names.
	CheckProtocol    = Prefix + "lb-check-protocol"
	CheckPath        = Prefix + "lb-check-path"
	CheckDomain      = Prefix + "lb-check-domain"
	CheckStatusCodes = Prefix + "lb-check-status-codes"
	CheckTLS         = Prefix + "lb-check-tls"
)

// Protocol is what a listener or a health check speaks.
type Protocol string

// Protocols of robotlb/lb-protocol and robotlb/lb-check-protocol.
const (
	ProtocolTCP   Protocol = "tcp"
	ProtocolHTTP  Protocol = "http"
	ProtocolHTTPS Protocol = "https"
)

// Port error codes, written to status.loadBalancer.ingress[].ports[].error.
const (
	PortErrorProtocolNotSupported = "robotlb.aenix.io/ProtocolNotSupported"
	PortErrorNodePortNotAllocated = "robotlb.aenix.io/NodePortNotAllocated"
)

// ErrInvalid marks every error Parse returns for an annotation it rejects.
var ErrInvalid = errors.New("invalid annotation")

// ErrSourceRangesUnsupported marks the error for a service with
// spec.loadBalancerSourceRanges: Hetzner Cloud firewalls do not apply to
// load balancers, so nothing could enforce the ranges. It comes with
// ErrInvalid.
var ErrSourceRangesUnsupported = errors.New("source ranges are not supported")

var (
	errEmpty      = errors.New("empty")
	errNotBoolean = errors.New("not a boolean")
	errNotIPv4    = errors.New("not an IPv4 address")
	errNotDecimal = errors.New("not a decimal integer")
	errOutOfRange = errors.New("out of range")
	errNoNetwork  = errors.New("needs a private network")
)

// Settings is what a Service asks of its balancer.
type Settings struct {
	// Name is the robotlb/balancer annotation; empty when it is not set.
	Name string
	// Selector filters the target nodes; nil when the service has none.
	Selector labels.Selector
	// Location is robotlb/lb-location, else the configured default;
	// LocationExplicit tells the two apart.
	Location         string
	LocationExplicit bool
	// PrimaryIPv4 and PrimaryIPv6 are the Primary IPs of a new balancer,
	// each an ID or a name as annotated; empty lets Hetzner assign one.
	PrimaryIPv4 string
	PrimaryIPv6 string
	// IPv4RDNS and IPv6RDNS are the reverse DNS names of the public
	// addresses; empty leaves them as they are.
	IPv4RDNS  string
	IPv6RDNS  string
	Type      string
	Algorithm hetzner.Algorithm
	// Network is the private network of the balancer; empty means none.
	Network string
	// PrivateIP is the balancer's address in Network; empty lets Hetzner
	// pick one, and it is always empty without a network.
	PrivateIP string
	// PublicInterface is false for a balancer reachable only through
	// Network.
	PublicInterface bool
	ProxyProtocol   bool
	IPMode          corev1.LoadBalancerIPMode
	Mode            targets.Mode
	// Listeners are the balancer services of the exposable ports, in the
	// order of the service's ports; empty when no port can be exposed.
	Listeners []hetzner.Service
	// PortErrors are the ports that are not exposed, each with the reason.
	PortErrors []corev1.PortStatus
	// HTTP is how every listener handles its traffic.
	HTTP HTTP
	// HealthCheck is what the robotlb/lb-check-* annotations change in the
	// health check of every listener.
	HealthCheck HealthCheckOverride
	// Paused is set by robotlb/paused "true"; a paused service's Settings
	// carry nothing else.
	Paused bool
	// Warnings name what the service asks for that its balancer cannot do,
	// none of which stops it from getting one.
	Warnings []string
}

// HTTP is the protocol of the listeners and what it brings.
type HTTP struct {
	// Protocol is tcp without robotlb/lb-protocol.
	Protocol Protocol
	// Certificates are the IDs or names of uploaded certificates;
	// ManagedCertificateDomains are the domains of a certificate Hetzner
	// issues. An https balancer has exactly one of them.
	Certificates              []string
	ManagedCertificateDomains []string
	RedirectHTTP              bool
	StickySessions            bool
	// CookieName and CookieLifetime are the sticky sessions cookie; empty
	// and zero leave Hetzner's defaults.
	CookieName     string
	CookieLifetime time.Duration
}

// HealthCheckOverride is what the robotlb/lb-check-* annotations change in
// the automatic health check; its zero value changes nothing.
type HealthCheckOverride struct {
	// Protocol, when set, checks each listener's node port over it instead
	// of the automatic choice.
	Protocol Protocol
	// Path, Domain and StatusCodes apply to an http or https check; empty
	// leaves Hetzner's defaults, and the automatic check its path.
	Path        string
	Domain      string
	StatusCodes []string
	// TLS verifies the certificate of an https check.
	TLS bool
}

// Private reports whether the balancer targets the nodes' private
// addresses, which it does in a private network.
func (s *Settings) Private() bool {
	return s.Network != ""
}

const (
	healthzPath = "/healthz"
	// kube-proxy answers /healthz on this port on every node.
	kubeProxyHealthzPort = 10256
)

// Parse reads the robotlb/* annotations and ports of svc over the defaults
// in cfg. Every rejected annotation is reported, marked with ErrInvalid and
// named by its key and its value.
func Parse(svc *corev1.Service, cfg *config.Config) (*Settings, error) {
	r := &reader{values: svc.Annotations}

	settings := &Settings{
		Name:            parse(r, Balancer, "", nonEmpty),
		Selector:        parse(r, NodeSelector, nil, parseSelector),
		Location:        parse(r, Location, cfg.DefaultLBLocation, nonEmpty),
		Type:            parse(r, BalancerType, cfg.DefaultLBType, nonEmpty),
		Algorithm:       parse(r, Algorithm, cfg.DefaultLBAlgorithm, hetzner.ParseAlgorithm),
		Network:         cfg.DefaultNetwork,
		PublicInterface: parse(r, PublicInterface, true, parseBool),
		ProxyProtocol:   parse(r, ProxyMode, cfg.DefaultLBProxyModeEnabled, parseBool),
		Mode:            mode(svc, cfg),
	}

	if network, ok := svc.Annotations[Network]; ok {
		settings.Network = network
	}

	if settings.Private() {
		settings.PrivateIP = parse(r, PrivateIP, "", parseIPv4)
	}

	if !settings.PublicInterface && !settings.Private() {
		r.reject(PublicInterface, errors.Wrapf(errNoNetwork, "%q", svc.Annotations[PublicInterface]))
	}

	ipMode := cfg.DefaultIPMode
	if settings.ProxyProtocol {
		ipMode = corev1.LoadBalancerIPModeProxy
	}

	settings.IPMode = parse(r, IPMode, ipMode, config.ParseIPMode)

	timing := hetzner.HealthCheck{
		Interval: parse(r, CheckInterval, cfg.DefaultLBInterval, seconds(hetzner.MinHealthCheckInterval, hetzner.MaxHealthCheckInterval)),
		Timeout:  parse(r, Timeout, cfg.DefaultLBTimeout, seconds(hetzner.MinHealthCheckTimeout, hetzner.MaxHealthCheckTimeout)),
		Retries:  parse(r, Retries, cfg.DefaultLBRetries, integer(hetzner.MinHealthCheckRetries, hetzner.MaxHealthCheckRetries)),
	}

	settings.Listeners, settings.PortErrors = ports(svc, cfg, timing, settings.ProxyProtocol)

	if len(r.errs) > 0 {
		return nil, errors.Join(r.errs...)
	}

	return settings, nil
}

func mode(svc *corev1.Service, cfg *config.Config) targets.Mode {
	switch {
	case !cfg.DynamicNodeSelector:
		return targets.ModeSelectorOnly
	case svc.Spec.ExternalTrafficPolicy == corev1.ServiceExternalTrafficPolicyLocal:
		return targets.ModeLocal
	default:
		return targets.ModeCluster
	}
}

func ports(svc *corev1.Service, cfg *config.Config, timing hetzner.HealthCheck, proxyProtocol bool) ([]hetzner.Service, []corev1.PortStatus) {
	var (
		listeners  []hetzner.Service
		portErrors []corev1.PortStatus
	)

	for _, port := range svc.Spec.Ports {
		protocol := port.Protocol
		if protocol == "" {
			protocol = corev1.ProtocolTCP
		}

		switch {
		case protocol != corev1.ProtocolTCP:
			portErrors = append(portErrors, corev1.PortStatus{Port: port.Port, Protocol: protocol, Error: new(PortErrorProtocolNotSupported)})
		case port.NodePort == 0:
			portErrors = append(portErrors, corev1.PortStatus{Port: port.Port, Protocol: protocol, Error: new(PortErrorNodePortNotAllocated)})
		default:
			listeners = append(listeners, hetzner.Service{
				ListenPort:      int(port.Port),
				DestinationPort: int(port.NodePort),
				ProxyProtocol:   proxyProtocol,
				HealthCheck:     healthCheck(svc, cfg, timing, int(port.NodePort)),
			})
		}
	}

	return listeners, portErrors
}

func healthCheck(svc *corev1.Service, cfg *config.Config, check hetzner.HealthCheck, nodePort int) hetzner.HealthCheck {
	local := svc.Spec.ExternalTrafficPolicy == corev1.ServiceExternalTrafficPolicyLocal

	switch {
	case local && cfg.LocalHealthCheck == config.LocalHealthCheckHealthCheckNodePort && svc.Spec.HealthCheckNodePort != 0:
		check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, int(svc.Spec.HealthCheckNodePort), healthzPath
	case !local && cfg.ClusterHealthz:
		check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, kubeProxyHealthzPort, healthzPath
	default:
		check.Protocol, check.Port = hetzner.HealthCheckTCP, nodePort
	}

	return check
}

// reader collects every rejected annotation of a service.
type reader struct {
	values map[string]string
	errs   []error
}

func (r *reader) reject(key string, err error) {
	r.errs = append(r.errs, errors.Mark(errors.Wrap(err, key), ErrInvalid))
}

// parse returns the annotation key parsed by parseValue, or fallback when the
// service does not have the annotation or it is rejected.
func parse[T any](r *reader, key string, fallback T, parseValue func(string) (T, error)) T {
	value, ok := r.values[key]
	if !ok {
		return fallback
	}

	parsed, err := parseValue(value)
	if err != nil {
		r.reject(key, err)

		return fallback
	}

	return parsed
}

func nonEmpty(value string) (string, error) {
	if value == "" {
		return "", errors.Wrapf(errEmpty, "%q", value)
	}

	return value, nil
}

func parseSelector(value string) (labels.Selector, error) {
	selector, err := labels.Parse(value)

	return selector, errors.Wrapf(err, "%q", value)
}

func parseBool(value string) (bool, error) {
	switch value {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}

	return false, errors.Wrapf(errNotBoolean, "%q, want true or false", value)
}

func parseIPv4(value string) (string, error) {
	ip, err := netip.ParseAddr(value)
	if err != nil || !ip.Is4() {
		return "", errors.Wrapf(errNotIPv4, "%q", value)
	}

	return value, nil
}

func integer(low, high int) func(string) (int, error) {
	return func(value string) (int, error) {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, errors.Wrapf(errNotDecimal, "%q", value)
		}

		if parsed < int64(low) || parsed > int64(high) {
			return 0, errors.Wrapf(errOutOfRange, "%q, want %d to %d", value, low, high)
		}

		return int(parsed), nil
	}
}

func seconds(low, high time.Duration) func(string) (time.Duration, error) {
	return func(value string) (time.Duration, error) {
		parsed, err := integer(int(low/time.Second), int(high/time.Second))(value)

		return time.Duration(parsed) * time.Second, err
	}
}

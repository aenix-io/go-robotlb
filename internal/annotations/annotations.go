// Package annotations turns a Service and the configured defaults into the
// balancer settings, targets mode and listeners the controller acts on.
package annotations

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"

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
	// PortErrorTypeLimit is the error of a port the balancer type has no
	// place for.
	PortErrorTypeLimit = "robotlb.aenix.io/BalancerTypeLimitExceeded"
)

// ErrInvalid marks every error Parse returns for an annotation or a spec
// field it rejects.
var ErrInvalid = errors.New("invalid annotation")

// ErrSourceRangesUnsupported marks the error for a service with source
// ranges, in its spec or in the older annotation: Hetzner Cloud firewalls do
// not apply to load balancers, so nothing could enforce the ranges. It comes
// with ErrInvalid.
var ErrSourceRangesUnsupported = errors.New("unsupported: Hetzner Cloud firewalls do not apply to load balancers")

var (
	errEmpty      = errors.New("empty")
	errNotBoolean = errors.New("not a boolean")
	errNotIPv4    = errors.New("not an IPv4 address")
	errNotDecimal = errors.New("not a decimal integer")
	errOutOfRange = errors.New("out of range")
	errNoNetwork  = errors.New("needs a private network")
	errProtocol   = errors.New("not a protocol")
	errNotID      = errors.New("not a positive ID or a name without spaces")
	errNotDNSName = errors.New("not a lowercase DNS name")
	errNotPath    = errors.New("not a path starting with / and without whitespace")
	errNotToken   = errors.New("not an HTTP token")
	errNotStatus  = errors.New("not three digits or ?")
)

const sessionAffinityWarning = "spec.sessionAffinity: ClientIP: Hetzner Cloud load balancers have no client IP affinity, " +
	"so the balancer spreads a client's connections over the nodes"

// Settings is what a Service asks of its balancer.
type Settings struct {
	// Name is the robotlb/balancer annotation; empty when it is not set.
	Name string
	// Selector filters the target nodes; nil when the service has none.
	Selector labels.Selector
	// Location is robotlb/lb-location, else the configured default.
	Location string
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
	// HealthCheck is what robotlb/lb-check-protocol, -path, -domain and
	// -status-codes change in the health check of every listener.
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

// HealthCheckOverride is what robotlb/lb-check-protocol, -path, -domain
// and -status-codes change in the automatic health check; its zero value
// changes nothing.
type HealthCheckOverride struct {
	// Protocol, when set, checks each listener's node port over it instead
	// of the automatic choice; https is an HTTP check with TLS.
	Protocol Protocol
	// Path, Domain and StatusCodes apply to an http or https check; an
	// empty path is /, and empty domain and status codes leave Hetzner's
	// defaults.
	Path        string
	Domain      string
	StatusCodes []string
}

// Private reports whether the balancer targets the nodes' private
// addresses, which it does in a private network.
func (s *Settings) Private() bool {
	return s.Network != ""
}

const (
	// redirectTarget is the port a redirect sends HTTP to HTTPS on, and
	// redirectSource the port it holds.
	redirectTarget = 443
	redirectSource = 80

	healthzPath = "/healthz"
	// kube-proxy answers /healthz on this port on every node.
	kubeProxyHealthzPort = 10256
)

// Parse reads the robotlb/* annotations and ports of svc over the defaults
// in cfg. Every rejected annotation is reported, marked with ErrInvalid and
// named by its key and its value.
//
// A service with robotlb/paused "true" gets Settings with Paused and nothing
// else, whatever else it asks for.
func Parse(svc *corev1.Service, cfg *config.Config) (*Settings, error) {
	r := &reader{values: svc.Annotations}

	if parse(r, Paused, false, parseBool) {
		return &Settings{Paused: true}, nil
	}

	settings := &Settings{
		Name:            parse(r, Balancer, "", nonEmpty),
		Selector:        parse(r, NodeSelector, nil, parseSelector),
		Location:        parse(r, Location, cfg.DefaultLBLocation, nonEmpty),
		PrimaryIPv4:     parse(r, PrimaryIPv4, "", primaryIP),
		PrimaryIPv6:     parse(r, PrimaryIPv6, "", primaryIP),
		IPv4RDNS:        parse(r, IPv4RDNS, "", dnsName),
		IPv6RDNS:        parse(r, IPv6RDNS, "", dnsName),
		Type:            parse(r, BalancerType, cfg.DefaultLBType, nonEmpty),
		Algorithm:       parse(r, Algorithm, cfg.DefaultLBAlgorithm, hetzner.ParseAlgorithm),
		Network:         cfg.DefaultNetwork,
		PublicInterface: parse(r, PublicInterface, true, parseBool),
		ProxyProtocol:   parse(r, ProxyMode, cfg.DefaultLBProxyModeEnabled, parseBool),
		Mode:            mode(svc, cfg),
		HTTP:            parseHTTP(r),
		Warnings:        checkSpec(r, svc),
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

	timing := parseHealthCheckTiming(r, cfg)

	settings.Listeners, settings.PortErrors = ports(svc, timing, httpCheckPort(svc, cfg), settings.ProxyProtocol)
	settings.HealthCheck = parseHealthCheck(r)
	settings.applyToListeners()
	checkRedirect(r, settings)

	if len(r.errs) > 0 {
		return nil, errors.Join(r.errs...)
	}

	return settings, nil
}

func parseHealthCheckTiming(r *reader, cfg *config.Config) hetzner.HealthCheck {
	timing := hetzner.HealthCheck{
		Interval: parse(r, CheckInterval, cfg.DefaultLBInterval, seconds(hetzner.MinHealthCheckInterval, hetzner.MaxHealthCheckInterval)),
		Timeout:  parse(r, Timeout, cfg.DefaultLBTimeout, seconds(hetzner.MinHealthCheckTimeout, hetzner.MaxHealthCheckTimeout)),
		Retries:  parse(r, Retries, cfg.DefaultLBRetries, integer(hetzner.MinHealthCheckRetries, hetzner.MaxHealthCheckRetries)),
	}

	r.need(CheckInterval, timing.Interval >= timing.Timeout, Timeout, "must be at least the timeout of "+wholeSeconds(timing.Timeout))
	r.need(Timeout, timing.Interval >= timing.Timeout, CheckInterval, "must be at most the interval of "+wholeSeconds(timing.Interval))

	return timing
}

// checkRedirect rejects a redirect to HTTPS on a service without a
// listener on port 443, which Hetzner redirects to.
func checkRedirect(r *reader, settings *Settings) {
	r.need(HTTPRedirectHTTP, !settings.HTTP.RedirectHTTP || slices.ContainsFunc(settings.Listeners, func(listener hetzner.Service) bool {
		return listener.ListenPort == redirectTarget
	}), "", "needs a TCP port 443 with a node port")
}

// checkSpec rejects what svc asks of a balancer that it cannot honour and
// returns warnings for what it can do without.
func checkSpec(r *reader, svc *corev1.Service) []string {
	if ranges := svc.Spec.LoadBalancerSourceRanges; len(ranges) > 0 {
		r.reject("spec.loadBalancerSourceRanges", errors.Wrapf(ErrSourceRangesUnsupported, "%q", ranges))
	}

	if ranges := svc.Annotations[corev1.AnnotationLoadBalancerSourceRangesKey]; strings.TrimSpace(ranges) != "" {
		r.reject(corev1.AnnotationLoadBalancerSourceRangesKey, errors.Wrapf(ErrSourceRangesUnsupported, "%q", ranges))
	}

	if svc.Spec.SessionAffinity == corev1.ServiceAffinityClientIP {
		return []string{sessionAffinityWarning}
	}

	return nil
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

func ports(svc *corev1.Service, timing hetzner.HealthCheck, httpPort int, proxyProtocol bool) ([]hetzner.Service, []corev1.PortStatus) {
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
				HealthCheck:     healthCheck(timing, httpPort, int(port.NodePort)),
			})
		}
	}

	return listeners, portErrors
}

// httpCheckPort is the port the automatic health check asks over HTTP, or
// 0 when it connects to each listener's node port over TCP.
func httpCheckPort(svc *corev1.Service, cfg *config.Config) int {
	local := svc.Spec.ExternalTrafficPolicy == corev1.ServiceExternalTrafficPolicyLocal

	switch {
	case local && cfg.LocalHealthCheck == config.LocalHealthCheckHealthCheckNodePort && svc.Spec.HealthCheckNodePort != 0:
		return int(svc.Spec.HealthCheckNodePort)
	case !local && cfg.ClusterHealthz:
		return kubeProxyHealthzPort
	default:
		return 0
	}
}

func healthCheck(check hetzner.HealthCheck, httpPort, nodePort int) hetzner.HealthCheck {
	if httpPort == 0 {
		check.Protocol, check.Port = hetzner.HealthCheckTCP, nodePort
	} else {
		check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, httpPort, healthzPath
	}

	return check
}

func parseHTTP(r *reader) HTTP {
	settings := HTTP{
		Protocol:                  parse(r, ListenerProtocol, ProtocolTCP, parseProtocol),
		Certificates:              parse(r, HTTPCertificates, nil, list(nonEmpty)),
		ManagedCertificateDomains: parse(r, HTTPManagedCertificateDomains, nil, list(domainName)),
		RedirectHTTP:              parse(r, HTTPRedirectHTTP, false, parseBool),
		StickySessions:            parse(r, HTTPStickySessions, false, parseBool),
		CookieName:                parse(r, HTTPCookieName, "", atMost(hetzner.MaxCookieName, "characters", token)),
		CookieLifetime:            parse(r, HTTPCookieLifetime, 0, seconds(hetzner.MinCookieLifetime, hetzner.MaxCookieLifetime)),
	}

	https := settings.Protocol == ProtocolHTTPS
	needsHTTPS := "needs " + ListenerProtocol + " https"
	needsSticky := "needs " + HTTPStickySessions + ` "true"`

	r.need(HTTPCertificates, https, ListenerProtocol, needsHTTPS)
	r.need(HTTPManagedCertificateDomains, https, ListenerProtocol, needsHTTPS)
	r.need(HTTPRedirectHTTP, https, ListenerProtocol, needsHTTPS)
	r.need(HTTPStickySessions, settings.Protocol != ProtocolTCP, ListenerProtocol, "needs "+ListenerProtocol+" http or https")
	r.need(HTTPCookieName, settings.StickySessions, HTTPStickySessions, needsSticky)
	r.need(HTTPCookieLifetime, settings.StickySessions, HTTPStickySessions, needsSticky)

	if https {
		r.need(HTTPManagedCertificateDomains, !r.has(HTTPCertificates), HTTPCertificates, "conflicts with "+HTTPCertificates)
		r.need(ListenerProtocol, r.has(HTTPCertificates) || r.has(HTTPManagedCertificateDomains), "",
			"needs "+HTTPCertificates+" or "+HTTPManagedCertificateDomains)
	}

	return settings
}

// parseHealthCheck reads the annotations of a HealthCheckOverride. Its
// path, domain and status codes need an explicit http or https check: the
// automatic one keeps its own path.
func parseHealthCheck(r *reader) HealthCheckOverride {
	override := HealthCheckOverride{
		Protocol:    parse(r, CheckProtocol, "", parseProtocol),
		Path:        parse(r, CheckPath, "", atMost(hetzner.MaxCheckPath, "characters", absolutePath)),
		Domain:      parse(r, CheckDomain, "", atMost(hetzner.MaxCheckDomain, "characters", dnsName)),
		StatusCodes: parse(r, CheckStatusCodes, nil, atMost(hetzner.MaxStatusCodes, "codes", list(statusCode))),
	}

	httpCheck := override.Protocol == ProtocolHTTP || override.Protocol == ProtocolHTTPS

	for _, key := range []string{CheckPath, CheckDomain, CheckStatusCodes} {
		r.need(key, httpCheck, CheckProtocol, "needs "+CheckProtocol+" http or https")
	}

	return override
}

// applyToListeners gives every listener the protocol and HTTP options of
// s.HTTP, and the health check s.HealthCheck asks for on its node port. A
// redirect goes on the listener of port 443 only; port 80 then serves plain
// HTTP until the Hetzner layer hands it to the redirect.
func (s *Settings) applyToListeners() {
	for i := range s.Listeners {
		listener := &s.Listeners[i]

		if s.HTTP.Protocol != ProtocolTCP {
			listener.Protocol = hetzner.ServiceProtocol(s.HTTP.Protocol)
			listener.HTTP = &hetzner.HTTPOptions{
				Certificates:   s.HTTP.Certificates,
				StickySessions: s.HTTP.StickySessions,
				CookieName:     s.HTTP.CookieName,
				CookieLifetime: s.HTTP.CookieLifetime,
			}

			switch {
			case s.HTTP.RedirectHTTP && listener.ListenPort == redirectTarget:
				listener.HTTP.RedirectHTTP = true
			case s.HTTP.RedirectHTTP && listener.ListenPort == redirectSource:
				listener.Protocol, listener.HTTP.Certificates = hetzner.ServiceHTTP, nil
			}
		}

		check := &listener.HealthCheck

		switch s.HealthCheck.Protocol {
		case "":
		case ProtocolTCP:
			check.Protocol, check.Port, check.Path, check.HTTP = hetzner.HealthCheckTCP, listener.DestinationPort, "", nil
		case ProtocolHTTP, ProtocolHTTPS:
			check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, listener.DestinationPort, cmp.Or(s.HealthCheck.Path, "/")
			check.HTTP = &hetzner.HTTPCheck{
				Domain:      s.HealthCheck.Domain,
				StatusCodes: s.HealthCheck.StatusCodes,
				TLS:         s.HealthCheck.Protocol == ProtocolHTTPS,
			}
		}
	}
}

// reader collects every rejected annotation of a service.
type reader struct {
	values   map[string]string
	errs     []error
	rejected map[string]bool
}

func (r *reader) has(key string) bool {
	_, ok := r.values[key]

	return ok
}

func (r *reader) reject(key string, err error) {
	if r.rejected == nil {
		r.rejected = map[string]bool{}
	}

	r.rejected[key] = true
	r.errs = append(r.errs, errors.Mark(errors.Wrap(err, key), ErrInvalid))
}

// need rejects the annotation key, when the service has it, for reason,
// unless ok, or unless key or the annotation it depends on is already
// rejected.
func (r *reader) need(key string, ok bool, dependsOn, reason string) {
	if ok || !r.has(key) || r.rejected[key] || r.rejected[dependsOn] {
		return
	}

	r.reject(key, errors.Newf("%q: %s", r.values[key], reason))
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

// list splits value at commas and checks each entry, without the spaces
// around it, with parseEntry.
func list(parseEntry func(string) (string, error)) func(string) ([]string, error) {
	return func(value string) ([]string, error) {
		entries := strings.Split(value, ",")

		for i, entry := range entries {
			parsed, err := parseEntry(strings.TrimSpace(entry))
			if err != nil {
				return nil, errors.Wrapf(err, "%q", value)
			}

			entries[i] = parsed
		}

		return entries, nil
	}
}

func parseProtocol(value string) (Protocol, error) {
	switch protocol := Protocol(value); protocol {
	case ProtocolTCP, ProtocolHTTP, ProtocolHTTPS:
		return protocol, nil
	}

	return "", errors.Wrapf(errProtocol, "%q, want tcp, http or https", value)
}

// primaryIP accepts a positive decimal ID, or any other value without
// spaces as a name.
func primaryIP(value string) (string, error) {
	if value == "" || strings.ContainsFunc(value, unicode.IsSpace) {
		return "", errors.Wrapf(errNotID, "%q", value)
	}

	if strings.Trim(value, "0123456789") == "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 {
			return "", errors.Wrapf(errNotID, "%q", value)
		}
	}

	return value, nil
}

func dnsName(value string) (string, error) {
	if len(validation.IsDNS1123Subdomain(value)) > 0 {
		return "", errors.Wrapf(errNotDNSName, "%q", value)
	}

	return value, nil
}

// domainName is a DNS name that may start with the wildcard label "*.".
func domainName(value string) (string, error) {
	name, _ := strings.CutPrefix(value, "*.")
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		return "", errors.Wrapf(errNotDNSName, "%q", value)
	}

	return value, nil
}

func absolutePath(value string) (string, error) {
	if !strings.HasPrefix(value, "/") || strings.ContainsFunc(value, unicode.IsSpace) {
		return "", errors.Wrapf(errNotPath, "%q", value)
	}

	return value, nil
}

// token is an HTTP token (RFC 9110, section 5.6.2), which a cookie name is.
func token(value string) (string, error) {
	isTokenChar := func(char rune) bool {
		return char < utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsDigit(char) || strings.ContainsRune("!#$%&'*+-.^_`|~", char))
	}

	if value == "" || strings.TrimFunc(value, isTokenChar) != "" {
		return "", errors.Wrapf(errNotToken, "%q", value)
	}

	return value, nil
}

// statusCode is a status code with "?" for any digit, such as 2??.
func statusCode(value string) (string, error) {
	if len(value) != len("200") || strings.Trim(value, "0123456789?") != "" {
		return "", errors.Wrapf(errNotStatus, "%q", value)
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

// atMost refuses what parseValue reads into more than limit characters or
// entries, which unit names.
func atMost[T string | []string](limit int, unit string, parseValue func(string) (T, error)) func(string) (T, error) {
	return func(value string) (T, error) {
		parsed, err := parseValue(value)
		if err == nil && len(parsed) > limit {
			var none T

			return none, errors.Wrapf(errOutOfRange, "%q, want at most %d %s", value, limit, unit)
		}

		return parsed, err
	}
}

func wholeSeconds(duration time.Duration) string {
	return strconv.FormatInt(int64(duration/time.Second), 10) + " seconds"
}

func seconds(low, high time.Duration) func(string) (time.Duration, error) {
	return func(value string) (time.Duration, error) {
		parsed, err := integer(int(low/time.Second), int(high/time.Second))(value)

		return time.Duration(parsed) * time.Second, err
	}
}

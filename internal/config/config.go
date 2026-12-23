// Package config reads the controller settings from flags and ROBOTLB_*
// environment variables, and rejects invalid ones before anything starts.
package config

import (
	"log/slog"
	"math"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/logging"
)

// ErrInvalid marks every error Load returns for a setting it rejects.
var ErrInvalid = errors.New("invalid configuration")

// ErrUnknownIPMode is returned by ParseIPMode for a value it does not accept.
var ErrUnknownIPMode = errors.New("unknown ipMode")

var errUnknownLocalHealthCheck = errors.New("unknown local health check")

// LocalHealthCheck is how a balancer checks the nodes of a service with
// externalTrafficPolicy Local.
type LocalHealthCheck string

const (
	// LocalHealthCheckHealthCheckNodePort checks the service's
	// healthCheckNodePort over HTTP at /healthz, which answers only on nodes
	// with a ready endpoint.
	LocalHealthCheckHealthCheckNodePort LocalHealthCheck = "healthcheck-nodeport"
	// LocalHealthCheckNodePort checks the service's nodePort over TCP.
	LocalHealthCheckNodePort LocalHealthCheck = "nodeport"
)

// Secret is a string that formats, marshals and logs as [redacted].
type Secret string

const redacted = "[redacted]"

// String hides the secret from the %v, %s, %q and %x verbs.
func (Secret) String() string { return redacted }

// GoString hides the secret from the %#v verb.
func (Secret) GoString() string { return redacted }

// MarshalText hides the secret from encoding/json and slog's handlers.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// Config is the validated controller configuration.
type Config struct {
	HCloudToken Secret
	// HCloudEndpoint is the Hetzner Cloud API URL; empty is the public API.
	HCloudEndpoint            string
	ClusterName               string
	DefaultNetwork            string
	DynamicNodeSelector       bool
	DefaultLBRetries          int
	DefaultLBTimeout          time.Duration
	DefaultLBInterval         time.Duration
	DefaultLBLocation         string
	DefaultLBType             string
	DefaultLBAlgorithm        hetzner.Algorithm
	DefaultLBProxyModeEnabled bool
	DefaultIPMode             corev1.LoadBalancerIPMode
	IPv6Ingress               bool
	ResyncInterval            time.Duration
	LogLevel                  slog.Level
	LogFormat                 logging.Format

	LBClass         string
	HandleUnclassed bool
	// ServiceProxyName is the service-proxy-name label of the services to
	// serve; empty serves the services without the label.
	ServiceProxyName        string
	LeaderElect             bool
	LeaderElectionNamespace string
	LeaderElectionID        string
	MetricsBindAddress      string
	HealthProbeBindAddress  string
	ClusterHealthz          bool
	LocalHealthCheck        LocalHealthCheck
	MaxConcurrentReconciles int
}

const (
	keyHCloudToken             = "hcloud-token"
	keyHCloudEndpoint          = "hcloud-endpoint"
	keyClusterName             = "cluster-name"
	keyDefaultNetwork          = "default-network"
	keyDynamicNodeSelector     = "dynamic-node-selector"
	keyDefaultLBRetries        = "default-lb-retries"
	keyDefaultLBTimeout        = "default-lb-timeout"
	keyDefaultLBInterval       = "default-lb-interval"
	keyDefaultLBLocation       = "default-lb-location"
	keyDefaultLBType           = "default-lb-type"
	keyDefaultLBAlgorithm      = "default-lb-algorithm"
	keyDefaultLBProxyMode      = "default-lb-proxy-mode-enabled"
	keyDefaultIPMode           = "default-ip-mode"
	keyIPv6Ingress             = "ipv6-ingress"
	keyResyncInterval          = "resync-interval"
	keyLogLevel                = "log-level"
	keyLogFormat               = "log-format"
	keyLBClass                 = "lb-class"
	keyHandleUnclassed         = "handle-unclassed"
	keyServiceProxyName        = "service-proxy-name"
	keyLeaderElect             = "leader-elect"
	keyLeaderElectionNamespace = "leader-election-namespace"
	keyLeaderElectionID        = "leader-election-id"
	keyMetricsBindAddress      = "metrics-bind-address"
	keyHealthProbeBindAddress  = "health-probe-bind-address"
	keyClusterHealthz          = "cluster-healthz"
	keyLocalHealthCheck        = "local-health-check"
	keyMaxConcurrentReconciles = "max-concurrent-reconciles"

	envPrefix = "ROBOTLB"

	maxResyncInterval = 365 * 24 * time.Hour
)

// Bind defines every setting as a flag on flags and returns a viper that reads
// each one from its flag, else from ROBOTLB_ followed by the flag name in
// upper case with "-" as "_", else from the flag default.
func Bind(flags *pflag.FlagSet) (*viper.Viper, error) {
	// Integers are string flags: pflag's own integer flags parse "010" as
	// octal, and Load parses every setting the same way, flag or variable.
	flags.String(keyHCloudToken, "", "Hetzner Cloud API token (required, at least 16 characters)")
	flags.String(keyHCloudEndpoint, "", "Hetzner Cloud API base URL for tests and API mirrors: http or https, without credentials, query or fragment; http sends the API token unencrypted; empty is the public API")
	flags.String(keyClusterName, "", "DNS label put in front of default balancer names, for clusters that share a Hetzner project")
	flags.String(keyDefaultNetwork, "", "private network to attach balancers to when the service names none")
	boolFlag(flags, keyDynamicNodeSelector, true, "pick target nodes by the service's external traffic policy; false picks them by the robotlb/node-selector annotation alone")
	flags.String(keyDefaultLBRetries, "3", "health check retries, 1 to 5")
	flags.String(keyDefaultLBTimeout, "10", "health check timeout in seconds, 1 to 60, at most the interval")
	flags.String(keyDefaultLBInterval, "15", "health check interval in seconds, 3 to 60, at least the timeout")
	flags.String(keyDefaultLBLocation, "", "Hetzner location of new balancers; empty puts one in the location of its Primary IP, else the zone of its network, else hel1")
	flags.String(keyDefaultLBType, "lb11", "Hetzner balancer type")
	flags.String(keyDefaultLBAlgorithm, string(hetzner.AlgorithmLeastConnections), "balancer algorithm: round-robin or least-connections")
	boolFlag(flags, keyDefaultLBProxyMode, false, "speak the PROXY protocol to targets")
	flags.String(keyDefaultIPMode, string(corev1.LoadBalancerIPModeVIP), "ipMode in the service status: VIP or Proxy")
	boolFlag(flags, keyIPv6Ingress, false, "put the balancer's IPv6 address in the service status too")
	flags.String(keyResyncInterval, "300", "seconds after a successful reconcile at which the next one of a service nothing changed is scheduled, 1 to 31536000; the waits after refused targets or for a managed certificate never exceed it")
	flags.String(keyLogLevel, "INFO", "off, error, warn, info, debug or trace, or 0 to 5; empty is info")
	flags.String(keyLogFormat, string(logging.FormatJSON), "json or text")
	flags.String(keyLBClass, "robotlb.aenix.io/hetzner", "spec.loadBalancerClass served besides robotlb")
	boolFlag(flags, keyHandleUnclassed, true, "serve LoadBalancer services without a class")
	flags.String(keyServiceProxyName, "", "serve only services whose service.kubernetes.io/service-proxy-name label has this value; empty serves only services without the label")
	boolFlag(flags, keyLeaderElect, false, "reconcile only while holding the leader lease")
	flags.String(keyLeaderElectionNamespace, "", "namespace of the leader lease; empty is the controller's own")
	flags.String(keyLeaderElectionID, "robotlb-leader", "name of the leader lease, a DNS-1123 subdomain")
	flags.String(keyMetricsBindAddress, ":8080", "address of the metrics endpoint; 0 disables it")
	flags.String(keyHealthProbeBindAddress, ":8081", "address of the health and readiness probes; 0 disables them")
	boolFlag(flags, keyClusterHealthz, false, "check targets of externalTrafficPolicy Cluster services over HTTP at :10256/healthz")
	flags.String(keyLocalHealthCheck, string(LocalHealthCheckHealthCheckNodePort), "check for externalTrafficPolicy Local services: healthcheck-nodeport or nodeport")
	flags.String(keyMaxConcurrentReconciles, "4", "services reconciled at the same time")

	settings := viper.New()
	settings.SetEnvPrefix(envPrefix)
	settings.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	settings.AutomaticEnv()

	err := settings.BindPFlags(flags)
	if err != nil {
		return nil, errors.Wrap(err, "failed to bind flags")
	}

	return settings, nil
}

// boolFlag defines a boolean setting as a string flag, so that Load parses
// it as strictly as its variable; the flag alone means true.
func boolFlag(flags *pflag.FlagSet, key string, value bool, usage string) {
	flags.String(key, strconv.FormatBool(value), usage)
	flags.Lookup(key).NoOptDefVal = "true"
}

// Load reads and validates every setting. Each rejected setting is
// reported, marked with ErrInvalid and named by its flag and environment
// variable.
func Load(settings *viper.Viper) (*Config, error) {
	r := &reader{settings: settings}

	cfg := &Config{
		HCloudToken:               Secret(r.token()),
		HCloudEndpoint:            r.endpoint(keyHCloudEndpoint),
		ClusterName:               r.clusterName(),
		DefaultNetwork:            settings.GetString(keyDefaultNetwork),
		DynamicNodeSelector:       r.boolean(keyDynamicNodeSelector),
		DefaultLBRetries:          r.integer(keyDefaultLBRetries, hetzner.MinHealthCheckRetries, hetzner.MaxHealthCheckRetries),
		DefaultLBTimeout:          r.seconds(keyDefaultLBTimeout, hetzner.MinHealthCheckTimeout, hetzner.MaxHealthCheckTimeout),
		DefaultLBInterval:         r.seconds(keyDefaultLBInterval, hetzner.MinHealthCheckInterval, hetzner.MaxHealthCheckInterval),
		DefaultLBLocation:         settings.GetString(keyDefaultLBLocation),
		DefaultLBType:             settings.GetString(keyDefaultLBType),
		DefaultLBAlgorithm:        parse(r, keyDefaultLBAlgorithm, hetzner.ParseAlgorithm),
		DefaultLBProxyModeEnabled: r.boolean(keyDefaultLBProxyMode),
		DefaultIPMode:             parse(r, keyDefaultIPMode, ParseIPMode),
		IPv6Ingress:               r.boolean(keyIPv6Ingress),
		ResyncInterval:            r.seconds(keyResyncInterval, time.Second, maxResyncInterval),
		LogLevel:                  parse(r, keyLogLevel, logging.ParseLevel),
		LogFormat:                 parse(r, keyLogFormat, logging.ParseFormat),
		LBClass:                   r.lbClass(),
		HandleUnclassed:           r.boolean(keyHandleUnclassed),
		ServiceProxyName:          r.serviceProxyName(),
		LeaderElect:               r.boolean(keyLeaderElect),
		LeaderElectionNamespace:   r.namespace(keyLeaderElectionNamespace),
		LeaderElectionID:          r.objectName(keyLeaderElectionID),
		MetricsBindAddress:        r.bindAddress(keyMetricsBindAddress),
		HealthProbeBindAddress:    r.bindAddress(keyHealthProbeBindAddress),
		ClusterHealthz:            r.boolean(keyClusterHealthz),
		LocalHealthCheck:          parse(r, keyLocalHealthCheck, parseLocalHealthCheck),
		MaxConcurrentReconciles:   r.integer(keyMaxConcurrentReconciles, 1, math.MaxInt32),
	}

	r.intervalAtLeastTimeout(cfg.DefaultLBInterval, cfg.DefaultLBTimeout)

	if len(r.errs) > 0 {
		return nil, errors.Join(r.errs...)
	}

	return cfg, nil
}

// ParseIPMode parses an ipMode setting: VIP or Proxy, case-sensitive.
func ParseIPMode(value string) (corev1.LoadBalancerIPMode, error) {
	switch mode := corev1.LoadBalancerIPMode(value); mode {
	case corev1.LoadBalancerIPModeVIP, corev1.LoadBalancerIPModeProxy:
		return mode, nil
	}

	return "", errors.Wrapf(ErrUnknownIPMode, "%q, want %s or %s", value, corev1.LoadBalancerIPModeVIP, corev1.LoadBalancerIPModeProxy)
}

func parseLocalHealthCheck(value string) (LocalHealthCheck, error) {
	switch check := LocalHealthCheck(value); check {
	case LocalHealthCheckHealthCheckNodePort, LocalHealthCheckNodePort:
		return check, nil
	}

	return "", errors.Wrapf(errUnknownLocalHealthCheck, "%q, want %s or %s", value, LocalHealthCheckHealthCheckNodePort, LocalHealthCheckNodePort)
}

// reader reads settings as strings, viper's typed getters being lenient in
// ways the settings must not be, and collects every rejection.
type reader struct {
	settings *viper.Viper
	errs     []error
	rejected map[string]bool
}

func (r *reader) reject(key string, err error) {
	if r.rejected == nil {
		r.rejected = map[string]bool{}
	}

	r.rejected[key] = true
	r.errs = append(r.errs, errors.Mark(errors.Wrapf(err, "--%s (%s)", key, envName(key)), ErrInvalid))
}

// intervalAtLeastTimeout rejects a default interval below the default
// timeout, which Hetzner refuses in a health check, unless either of them is
// already rejected.
func (r *reader) intervalAtLeastTimeout(interval, timeout time.Duration) {
	if interval >= timeout || r.rejected[keyDefaultLBInterval] || r.rejected[keyDefaultLBTimeout] {
		return
	}

	r.reject(keyDefaultLBInterval, errors.Newf("%d is below the timeout %d of --%s (%s)",
		interval/time.Second, timeout/time.Second, keyDefaultLBTimeout, envName(keyDefaultLBTimeout)))
}

func envName(key string) string {
	return envPrefix + "_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

func parse[T any](r *reader, key string, parser func(string) (T, error)) T {
	value, err := parser(r.settings.GetString(key))
	if err != nil {
		r.reject(key, err)
	}

	return value
}

// minTokenLength is far below the 64 characters of a Hetzner Cloud API
// token. Redaction replaces the token wherever it occurs, and a shorter
// one would match the syntax a log handler writes around it.
const minTokenLength = 16

// The error never shows the token.
func (r *reader) token() string {
	value := r.settings.GetString(keyHCloudToken)

	switch {
	case value == "":
		r.reject(keyHCloudToken, errors.New("must be set"))
	case utf8.RuneCountInString(value) < minTokenLength:
		r.reject(keyHCloudToken, errors.Newf("is shorter than %d characters", minTokenLength))
	}

	return value
}

func (r *reader) boolean(key string) bool {
	raw := r.settings.GetString(key)

	value, err := strconv.ParseBool(raw)
	if err != nil {
		r.reject(key, errors.Newf("%q is not a boolean, want true or false", raw))
	}

	return value
}

func (r *reader) integer(key string, low, high int) int {
	raw := r.settings.GetString(key)

	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		r.reject(key, errors.Newf("%q is not a decimal integer", raw))

		return 0
	}

	if value < int64(low) || value > int64(high) {
		r.reject(key, errors.Newf("%d is outside %d to %d", value, low, high))
	}

	return int(value)
}

func (r *reader) seconds(key string, low, high time.Duration) time.Duration {
	return time.Duration(r.integer(key, int(low/time.Second), int(high/time.Second))) * time.Second
}

// endpoint reads an http or https URL that paths can be appended to: no
// query and no fragment. It refuses credentials and never echoes the value,
// which could carry them, into the error.
func (r *reader) endpoint(key string) string {
	raw := r.settings.GetString(key)
	if raw == "" {
		return ""
	}

	// The client appends request paths to the URL, so even an empty query or
	// fragment would swallow them.
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(raw, "#") {
		r.reject(key, errors.New("is not an http or https URL with a host and without credentials, query or fragment"))
	}

	return raw
}

// An empty cluster name is none.
func (r *reader) clusterName() string {
	name := r.settings.GetString(keyClusterName)
	if name == "" {
		return ""
	}

	problems := validation.IsDNS1123Label(name)
	if len(problems) > 0 {
		r.reject(keyClusterName, errors.Newf("%q is not a DNS label: %s", name, strings.Join(problems, "; ")))
	}

	return name
}

// bindAddress reads a listen address: host:port with a decimal port, or 0,
// which turns the listener off. The host is empty for every interface, an IP
// address, or localhost.
func (r *reader) bindAddress(key string) string {
	address := r.settings.GetString(key)
	if address == "0" {
		return address
	}

	host, port, err := net.SplitHostPort(address)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}

	if err != nil {
		r.reject(key, errors.Newf("%q is not host:port with a decimal port from 0 to 65535, or 0", address))

		return address
	}

	if !listenHost(host) {
		r.reject(key, errors.Newf("%q has a host that is not empty, an IP address or localhost", address))
	}

	return address
}

func listenHost(host string) bool {
	if host == "" || host == "localhost" {
		return true
	}

	_, err := netip.ParseAddr(host)

	return err == nil
}

func (r *reader) objectName(key string) string {
	name := r.settings.GetString(key)

	problems := validation.IsDNS1123Subdomain(name)
	if len(problems) > 0 {
		r.reject(key, errors.Newf("%q is not an object name: %s", name, strings.Join(problems, "; ")))
	}

	return name
}

// An empty namespace is the controller's own.
func (r *reader) namespace(key string) string {
	namespace := r.settings.GetString(key)
	if namespace == "" {
		return ""
	}

	problems := validation.IsDNS1123Label(namespace)
	if len(problems) > 0 {
		r.reject(key, errors.Newf("%q is not a namespace name: %s", namespace, strings.Join(problems, "; ")))
	}

	return namespace
}

// An empty service proxy name is the cluster's default proxy.
func (r *reader) serviceProxyName() string {
	name := r.settings.GetString(keyServiceProxyName)

	problems := validation.IsValidLabelValue(name)
	if len(problems) > 0 {
		r.reject(keyServiceProxyName, errors.Newf("%q is not a label value: %s", name, strings.Join(problems, "; ")))
	}

	return name
}

func (r *reader) lbClass() string {
	class := r.settings.GetString(keyLBClass)

	problems := validation.IsQualifiedName(class)
	if len(problems) > 0 {
		r.reject(keyLBClass, errors.Newf("%q is not a qualified name: %s", class, strings.Join(problems, "; ")))
	}

	return class
}

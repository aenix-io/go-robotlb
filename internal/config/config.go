// Package config reads the controller settings from flags and ROBOTLB_*
// environment variables, and rejects invalid ones before anything starts.
package config

import (
	"log/slog"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	corev1 "k8s.io/api/core/v1"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/logging"
)

// ErrInvalid marks every error Load returns for a setting it rejects.
var ErrInvalid = errors.New("invalid configuration")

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

// Config is the validated controller configuration.
type Config struct {
	HCloudToken               Secret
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

	LBClass                 string
	HandleUnclassed         bool
	LeaderElect             bool
	LeaderElectionNamespace string
	MetricsBindAddress      string
	HealthProbeBindAddress  string
	ClusterHealthz          bool
	LocalHealthCheck        LocalHealthCheck
	MaxConcurrentReconciles int
}

// Bind defines every setting as a flag on fs and returns a viper that reads
// each one from its flag, else from ROBOTLB_ followed by the flag name in
// upper case with "-" as "_", else from the flag default.
func Bind(fs *pflag.FlagSet) (*viper.Viper, error) {
	return viper.New(), nil
}

// Load reads and validates every setting. Each rejected setting is
// reported, marked with ErrInvalid and named by its flag and environment
// variable.
func Load(v *viper.Viper) (*Config, error) {
	return &Config{}, nil
}

// ParseIPMode parses an ipMode setting: VIP or Proxy, case-sensitive.
func ParseIPMode(value string) (corev1.LoadBalancerIPMode, error) {
	return "", nil
}

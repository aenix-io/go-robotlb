package config_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/logging"
)

const token = "hcloud0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV"

// load reads the configuration from args over the process environment, the
// way the robotlb command does.
func load(t *testing.T, args ...string) (*config.Config, error) {
	t.Helper()

	flags := pflag.NewFlagSet("robotlb", pflag.ContinueOnError)
	v, err := config.Bind(flags)
	require.NoError(t, err)
	require.NoError(t, flags.Parse(args))

	return config.Load(v) //nolint:wrapcheck // the tests assert on the error Load returns
}

// loadWithToken is load with a valid token on the command line.
func loadWithToken(t *testing.T, args ...string) (*config.Config, error) {
	t.Helper()

	return load(t, append([]string{"--hcloud-token=" + token}, args...)...)
}

// requireRejected asserts err rejects the setting by its flag and its
// environment variable.
func requireRejected(t *testing.T, err error, flag, env string) {
	t.Helper()

	require.Error(t, err)
	assert.True(t, errors.Is(err, config.ErrInvalid), "not marked invalid: %v", err)
	assert.Contains(t, err.Error(), "--"+flag)
	assert.Contains(t, err.Error(), env)
}

// assertRejectsFlagValues runs one parallel case per value of flag.
func assertRejectsFlagValues(t *testing.T, flag, env string, values ...string) {
	t.Helper()

	for _, value := range values {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			t.Parallel()

			_, err := loadWithToken(t, "--"+flag+"="+value)
			requireRejected(t, err, flag, env)
		})
	}
}

// defaults is the configuration of a process given nothing but the token.
func defaults() config.Config {
	return config.Config{
		HCloudToken:               token,
		DynamicNodeSelector:       true,
		DefaultLBRetries:          3,
		DefaultLBTimeout:          10 * time.Second,
		DefaultLBInterval:         15 * time.Second,
		DefaultLBType:             "lb11",
		DefaultLBAlgorithm:        hetzner.AlgorithmLeastConnections,
		DefaultLBProxyModeEnabled: false,
		DefaultIPMode:             corev1.LoadBalancerIPModeVIP,
		IPv6Ingress:               false,
		ResyncInterval:            300 * time.Second,
		LogLevel:                  slog.LevelInfo,
		LogFormat:                 logging.FormatJSON,
		LBClass:                   "robotlb.aenix.io/hetzner",
		HandleUnclassed:           true,
		LeaderElect:               false,
		LeaderElectionID:          "robotlb-leader",
		MetricsBindAddress:        ":8080",
		HealthProbeBindAddress:    ":8081",
		ClusterHealthz:            false,
		LocalHealthCheck:          config.LocalHealthCheckHealthCheckNodePort,
		MaxConcurrentReconciles:   4,
	}
}

// The 15 ROBOTLB_* settings keep the defaults existing installations rely
// on; the settings go-robotlb adds default to the values it documents.
func TestUnsetSettingsTakeTheirDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t)
	require.NoError(t, err)
	assert.Equal(t, defaults(), *cfg)
}

func TestEveryEnvironmentVariableIsReadUnderItsName(t *testing.T) {
	for name, value := range map[string]string{
		"ROBOTLB_HCLOUD_TOKEN":                  token,
		"ROBOTLB_CLUSTER_NAME":                  "prod",
		"ROBOTLB_DEFAULT_NETWORK":               "vswitch",
		"ROBOTLB_DYNAMIC_NODE_SELECTOR":         "false",
		"ROBOTLB_DEFAULT_LB_RETRIES":            "5",
		"ROBOTLB_DEFAULT_LB_TIMEOUT":            "7",
		"ROBOTLB_DEFAULT_LB_INTERVAL":           "20",
		"ROBOTLB_DEFAULT_LB_LOCATION":           "fsn1",
		"ROBOTLB_DEFAULT_LB_TYPE":               "lb21",
		"ROBOTLB_DEFAULT_LB_ALGORITHM":          "round-robin",
		"ROBOTLB_DEFAULT_LB_PROXY_MODE_ENABLED": "true",
		"ROBOTLB_DEFAULT_IP_MODE":               "Proxy",
		"ROBOTLB_IPV6_INGRESS":                  "true",
		"ROBOTLB_RESYNC_INTERVAL":               "600",
		"ROBOTLB_LOG_LEVEL":                     "DEBUG",
	} {
		t.Setenv(name, value)
	}

	cfg, err := load(t)
	require.NoError(t, err)

	want := defaults()
	want.ClusterName = "prod"
	want.DefaultNetwork = "vswitch"
	want.DynamicNodeSelector = false
	want.DefaultLBRetries = 5
	want.DefaultLBTimeout = 7 * time.Second
	want.DefaultLBInterval = 20 * time.Second
	want.DefaultLBLocation = "fsn1"
	want.DefaultLBType = "lb21"
	want.DefaultLBAlgorithm = hetzner.AlgorithmRoundRobin
	want.DefaultLBProxyModeEnabled = true
	want.DefaultIPMode = corev1.LoadBalancerIPModeProxy
	want.IPv6Ingress = true
	want.ResyncInterval = 600 * time.Second
	want.LogLevel = slog.LevelDebug
	assert.Equal(t, want, *cfg)
}

func TestNewSettingsFollowTheEnvironmentVariableNaming(t *testing.T) {
	for name, value := range map[string]string{
		"ROBOTLB_HCLOUD_TOKEN":              token,
		"ROBOTLB_LB_CLASS":                  "example.com/hetzner",
		"ROBOTLB_HANDLE_UNCLASSED":          "false",
		"ROBOTLB_SERVICE_PROXY_NAME":        "edge-proxy",
		"ROBOTLB_LEADER_ELECT":              "true",
		"ROBOTLB_LEADER_ELECTION_NAMESPACE": "robotlb",
		"ROBOTLB_LEADER_ELECTION_ID":        "robotlb-west.example.com",
		"ROBOTLB_HCLOUD_ENDPOINT":           "https://hcloud.example.com/v1",
		"ROBOTLB_METRICS_BIND_ADDRESS":      "0",
		"ROBOTLB_HEALTH_PROBE_BIND_ADDRESS": ":9090",
		"ROBOTLB_CLUSTER_HEALTHZ":           "true",
		"ROBOTLB_LOCAL_HEALTH_CHECK":        "nodeport",
		"ROBOTLB_MAX_CONCURRENT_RECONCILES": "2",
		"ROBOTLB_LOG_FORMAT":                "text",
	} {
		t.Setenv(name, value)
	}

	cfg, err := load(t)
	require.NoError(t, err)

	want := defaults()
	want.LBClass = "example.com/hetzner"
	want.HandleUnclassed = false
	want.ServiceProxyName = "edge-proxy"
	want.LeaderElect = true
	want.LeaderElectionNamespace = "robotlb"
	want.LeaderElectionID = "robotlb-west.example.com"
	want.HCloudEndpoint = "https://hcloud.example.com/v1"
	want.MetricsBindAddress = "0"
	want.HealthProbeBindAddress = ":9090"
	want.ClusterHealthz = true
	want.LocalHealthCheck = config.LocalHealthCheckNodePort
	want.MaxConcurrentReconciles = 2
	want.LogFormat = logging.FormatText
	assert.Equal(t, want, *cfg)
}

func TestBooleanFlagsWithoutAValueAreTrue(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t, "--ipv6-ingress", "--default-lb-proxy-mode-enabled")
	require.NoError(t, err)
	assert.True(t, cfg.IPv6Ingress)
	assert.True(t, cfg.DefaultLBProxyModeEnabled)
}

func TestBooleanFlagsAreParsedStrictlyWithTheOtherSettings(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{
		"dynamic-node-selector", "default-lb-proxy-mode-enabled", "ipv6-ingress",
		"handle-unclassed", "leader-elect", "cluster-healthz",
	} {
		_, err := loadWithToken(t, "--"+flag+"=yes", "--default-lb-retries=many")
		requireRejected(t, err, flag, "ROBOTLB_"+strings.ToUpper(strings.ReplaceAll(flag, "-", "_")))
		requireRejected(t, err, "default-lb-retries", "ROBOTLB_DEFAULT_LB_RETRIES")
	}
}

func TestEmptyLogLevelFlagMeansInfo(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t, "--log-level=")
	require.NoError(t, err)
	assert.Equal(t, slog.LevelInfo, cfg.LogLevel)
}

func TestFlagsOverrideTheEnvironment(t *testing.T) {
	t.Setenv("ROBOTLB_DEFAULT_LB_TYPE", "lb31")

	cfg, err := loadWithToken(t, "--default-lb-type=lb21")
	require.NoError(t, err)
	assert.Equal(t, "lb21", cfg.DefaultLBType)
}

// viper's own integer getters parse "010" as octal and "0x10" as hex; a
// number in a setting is decimal.
func TestIntegerSettingsAreDecimal(t *testing.T) {
	t.Setenv("ROBOTLB_DEFAULT_LB_TIMEOUT", "010")

	cfg, err := loadWithToken(t)
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, cfg.DefaultLBTimeout)
}

// An empty variable is unset, as Kubernetes renders an env entry with an
// empty value.
func TestEmptyEnvironmentVariablesKeepTheDefaults(t *testing.T) {
	for _, name := range []string{
		"ROBOTLB_CLUSTER_NAME", "ROBOTLB_DEFAULT_NETWORK", "ROBOTLB_DEFAULT_LB_LOCATION",
		"ROBOTLB_DEFAULT_LB_RETRIES", "ROBOTLB_IPV6_INGRESS", "ROBOTLB_LOG_LEVEL",
		"ROBOTLB_METRICS_BIND_ADDRESS", "ROBOTLB_HEALTH_PROBE_BIND_ADDRESS", "ROBOTLB_LEADER_ELECTION_NAMESPACE",
		"ROBOTLB_SERVICE_PROXY_NAME",
	} {
		t.Setenv(name, "")
	}

	cfg, err := loadWithToken(t)
	require.NoError(t, err)
	assert.Equal(t, defaults(), *cfg)
}

func TestMissingHCloudTokenIsRejected(t *testing.T) {
	t.Setenv("ROBOTLB_HCLOUD_TOKEN", "")

	_, err := load(t)
	requireRejected(t, err, "hcloud-token", "ROBOTLB_HCLOUD_TOKEN")
}

func TestHCloudTokenShorterThanSixteenCharactersIsRejectedWithoutShowingIt(t *testing.T) {
	t.Parallel()

	// The second one is 15 characters in 30 bytes.
	for _, short := range []string{"q7Wz5Kp2Xv9Lm3R", strings.Repeat("ä", 15)} {
		_, err := load(t, "--hcloud-token="+short, "--resync-interval=0")
		requireRejected(t, err, "hcloud-token", "ROBOTLB_HCLOUD_TOKEN")
		requireRejected(t, err, "resync-interval", "ROBOTLB_RESYNC_INTERVAL")

		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			assert.NotContains(t, fmt.Sprintf(verb, err), short, verb)
		}
	}
}

func TestHCloudTokenOfSixteenCharactersIsAccepted(t *testing.T) {
	t.Parallel()

	cfg, err := load(t, "--hcloud-token=q7Wz5Kp2Xv9Lm3Rt")
	require.NoError(t, err)
	assert.Equal(t, config.Secret("q7Wz5Kp2Xv9Lm3Rt"), cfg.HCloudToken)
}

func TestDNSLabelClusterNameIsAccepted(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"x", "staging", "eu-west-2", "7", strings.Repeat("z", 63)} {
		cfg, err := loadWithToken(t, "--cluster-name="+name)
		require.NoError(t, err, name)
		assert.Equal(t, name, cfg.ClusterName)
	}
}

func TestClusterNameThatIsNotADNSLabelIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "cluster-name", "ROBOTLB_CLUSTER_NAME",
		"Staging", "eu.west", "-edge", "edge-", "edge_1", "zürich", "a b", strings.Repeat("z", 64))
}

func TestResyncIntervalOfASecondToAYearIsAccepted(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]time.Duration{"1": time.Second, "31536000": 31536000 * time.Second} {
		cfg, err := loadWithToken(t, "--resync-interval="+value)
		require.NoError(t, err, value)
		assert.Equal(t, want, cfg.ResyncInterval)
	}
}

func TestResyncIntervalOutsideASecondToAYearIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "resync-interval", "ROBOTLB_RESYNC_INTERVAL", "0", "-1", "31536001", "1.5", "5m", "")
}

func TestDefaultIPModeCanBeSetToProxy(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t, "--default-ip-mode=Proxy")
	require.NoError(t, err)
	assert.Equal(t, corev1.LoadBalancerIPModeProxy, cfg.DefaultIPMode)
}

func TestUnknownDefaultIPModeIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-ip-mode", "ROBOTLB_DEFAULT_IP_MODE", "vip", "proxy", "Vip", "EXTERNAL", "PROXY", "")
}

func TestUnknownDefaultLBAlgorithmIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-algorithm", "ROBOTLB_DEFAULT_LB_ALGORITHM",
		"least-connection", "round_robin", "least_connections", "Round-Robin", "random", "")
}

func TestUnknownLocalHealthCheckIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "local-health-check", "ROBOTLB_LOCAL_HEALTH_CHECK", "tcp", "HealthCheck-NodePort", "")
}

// assertAccepts loads with --flag=value and asserts what it set.
func assertAccepts(t *testing.T, flag, value string, want any, got func(*config.Config) any, args ...string) {
	t.Helper()

	cfg, err := loadWithToken(t, append(args, "--"+flag+"="+value)...)
	require.NoError(t, err)
	assert.Equal(t, want, got(cfg))
}

func interval(cfg *config.Config) any { return cfg.DefaultLBInterval }
func timeout(cfg *config.Config) any  { return cfg.DefaultLBTimeout }
func retries(cfg *config.Config) any  { return cfg.DefaultLBRetries }

// The health check bounds are the Hetzner Cloud API's: interval 3 to 60
// seconds, timeout 1 to 60 seconds, retries 1 to 5.
func TestDefaultLBIntervalBelowThreeSecondsIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-interval", "ROBOTLB_DEFAULT_LB_INTERVAL", "2", "0", "-1")
}

func TestDefaultLBIntervalOfThreeSecondsIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-interval", "3", 3*time.Second, interval, "--default-lb-timeout=1")
}

func TestDefaultLBIntervalOfSixtySecondsIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-interval", "60", 60*time.Second, interval)
}

func TestDefaultLBIntervalAboveSixtySecondsIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-interval", "ROBOTLB_DEFAULT_LB_INTERVAL", "61")
}

func TestDefaultLBTimeoutBelowOneSecondIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-timeout", "ROBOTLB_DEFAULT_LB_TIMEOUT", "0", "-1")
}

func TestDefaultLBTimeoutOfOneSecondIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-timeout", "1", time.Second, timeout)
}

func TestDefaultLBTimeoutOfSixtySecondsIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-timeout", "60", 60*time.Second, timeout, "--default-lb-interval=60")
}

func TestDefaultLBTimeoutAboveSixtySecondsIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-timeout", "ROBOTLB_DEFAULT_LB_TIMEOUT", "61")
}

func TestDefaultLBIntervalBelowTheDefaultLBTimeoutIsRejected(t *testing.T) {
	t.Parallel()

	for name, args := range map[string][]string{
		"interval below the timeout":         {"--default-lb-interval=5", "--default-lb-timeout=10"},
		"interval below the default timeout": {"--default-lb-interval=5"},
		"timeout above the default interval": {"--default-lb-timeout=20"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := loadWithToken(t, append(args, "--resync-interval=0")...)
			requireRejected(t, err, "default-lb-interval", "ROBOTLB_DEFAULT_LB_INTERVAL")
			requireRejected(t, err, "default-lb-timeout", "ROBOTLB_DEFAULT_LB_TIMEOUT")
			requireRejected(t, err, "resync-interval", "ROBOTLB_RESYNC_INTERVAL")
		})
	}
}

func TestDefaultLBIntervalEqualToTheDefaultLBTimeoutIsAccepted(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t, "--default-lb-interval=10", "--default-lb-timeout=10")
	require.NoError(t, err)
	assert.Equal(t, 10*time.Second, cfg.DefaultLBInterval)
	assert.Equal(t, 10*time.Second, cfg.DefaultLBTimeout)
}

func TestDefaultLBIntervalAndTimeoutAreComparedOnlyWhenBothAreValid(t *testing.T) {
	t.Parallel()

	for flag, value := range map[string]string{"default-lb-interval": "abc", "default-lb-timeout": "61"} {
		t.Run(flag, func(t *testing.T) {
			t.Parallel()

			_, err := loadWithToken(t, "--"+flag+"="+value)
			require.Error(t, err)
			assert.Equal(t, 1, strings.Count(err.Error(), "--default-lb-"), "an invalid value is reported more than once: %v", err)
		})
	}
}

func TestDefaultLBRetriesBelowOneIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-retries", "ROBOTLB_DEFAULT_LB_RETRIES", "0", "-1")
}

func TestDefaultLBRetriesOfOneIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-retries", "1", 1, retries)
}

func TestDefaultLBRetriesOfFiveIsAccepted(t *testing.T) {
	t.Parallel()

	assertAccepts(t, "default-lb-retries", "5", 5, retries)
}

func TestDefaultLBRetriesAboveFiveIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "default-lb-retries", "ROBOTLB_DEFAULT_LB_RETRIES", "6")
}

func TestNonPositiveMaxConcurrentReconcilesIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "max-concurrent-reconciles", "ROBOTLB_MAX_CONCURRENT_RECONCILES", "0", "-1")
}

func TestIntegerSettingThatIsNotADecimalIntegerIsRejected(t *testing.T) {
	t.Parallel()

	for flag, env := range map[string]string{
		"default-lb-retries":        "ROBOTLB_DEFAULT_LB_RETRIES",
		"default-lb-timeout":        "ROBOTLB_DEFAULT_LB_TIMEOUT",
		"default-lb-interval":       "ROBOTLB_DEFAULT_LB_INTERVAL",
		"max-concurrent-reconciles": "ROBOTLB_MAX_CONCURRENT_RECONCILES",
	} {
		assertRejectsFlagValues(t, flag, env, "abc", "0x10", "1.5", "1e3", "")
	}
}

// viper's own boolean getter turns any value it cannot parse into false.
func TestBooleanSettingThatIsNotABooleanIsRejected(t *testing.T) {
	for flag, env := range map[string]string{
		"dynamic-node-selector":         "ROBOTLB_DYNAMIC_NODE_SELECTOR",
		"default-lb-proxy-mode-enabled": "ROBOTLB_DEFAULT_LB_PROXY_MODE_ENABLED",
		"ipv6-ingress":                  "ROBOTLB_IPV6_INGRESS",
		"handle-unclassed":              "ROBOTLB_HANDLE_UNCLASSED",
		"leader-elect":                  "ROBOTLB_LEADER_ELECT",
		"cluster-healthz":               "ROBOTLB_CLUSTER_HEALTHZ",
	} {
		t.Run(flag, func(t *testing.T) {
			t.Setenv(env, "yes")

			_, err := loadWithToken(t)
			requireRejected(t, err, flag, env)
		})
	}
}

// Kubernetes accepts any qualified name as spec.loadBalancerClass, so a
// class that is not one can never match a service.
func TestLBClassThatIsNotAQualifiedNameIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "lb-class", "ROBOTLB_LB_CLASS",
		"", "a/b/c", "-robotlb", "robot lb", "robotlb.aenix.io/", "Example.com/hetzner")
}

func TestServiceProxyNameThatIsNotALabelValueIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "service-proxy-name", "ROBOTLB_SERVICE_PROXY_NAME",
		" ", "edge proxy", "example.com/proxy", "-edge", "edge-", strings.Repeat("p", 64))
}

func TestServiceProxyNameIsEmptyOrALabelValue(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "cilium", "Edge_proxy.1", strings.Repeat("p", 63)} {
		assertAccepts(t, "service-proxy-name", value, value, func(cfg *config.Config) any { return cfg.ServiceProxyName })
	}
}

func TestMetricsBindAddressThatIsNotHostAndPortIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "metrics-bind-address", "ROBOTLB_METRICS_BIND_ADDRESS",
		"nonsense", "8080", "127.0.0.1", "[::1]", "")
}

func TestMetricsBindAddressWithAPortOutside0To65535IsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "metrics-bind-address", "ROBOTLB_METRICS_BIND_ADDRESS",
		":65536", ":-1", ":http", ":8080x")
}

func TestHealthProbeBindAddressThatIsNotHostAndPortIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "health-probe-bind-address", "ROBOTLB_HEALTH_PROBE_BIND_ADDRESS",
		"nonsense", "8081", "127.0.0.1", "[::1]", "")
}

func TestHealthProbeBindAddressWithAPortOutside0To65535IsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "health-probe-bind-address", "ROBOTLB_HEALTH_PROBE_BIND_ADDRESS",
		":65536", ":-1", ":http", ":8081x")
}

func TestMetricsBindAddressWithAHostThatIsNotAnIPAddressOrLocalhostIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "metrics-bind-address", "ROBOTLB_METRICS_BIND_ADDRESS",
		"node.example.com:8080", "Localhost:8080", "localhost.:8080", "10.0.0.256:8080", "[::1%]:8080", "bad host:8080")
}

func TestHealthProbeBindAddressWithAHostThatIsNotAnIPAddressOrLocalhostIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "health-probe-bind-address", "ROBOTLB_HEALTH_PROBE_BIND_ADDRESS",
		"node.example.com:8081", "Localhost:8081", "localhost.:8081", "10.0.0.256:8081", "[::1%]:8081", "bad host:8081")
}

// 0 turns the metrics server or the probes off.
func TestBindAddressesAcceptHostAndPortOrZero(t *testing.T) {
	t.Parallel()

	for _, value := range []string{
		"0", ":0", ":8080", "127.0.0.1:9090", "[::1]:8081", "[fe80::1%eth0]:8081", "localhost:65535",
	} {
		assertAccepts(t, "metrics-bind-address", value, value, func(cfg *config.Config) any { return cfg.MetricsBindAddress })
		assertAccepts(t, "health-probe-bind-address", value, value, func(cfg *config.Config) any { return cfg.HealthProbeBindAddress })
	}
}

// An empty endpoint is the public Hetzner Cloud API.
func TestHCloudEndpointIsEmptyOrAnHTTPOrHTTPSURL(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "http://127.0.0.1:8080", "https://hcloud.example.com/v1"} {
		assertAccepts(t, "hcloud-endpoint", value, value, func(cfg *config.Config) any { return cfg.HCloudEndpoint })
	}
}

func TestHCloudEndpointThatIsNotAnHTTPOrHTTPSURLIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "hcloud-endpoint", "ROBOTLB_HCLOUD_ENDPOINT",
		"hcloud.example.com", "ftp://hcloud.example.com", "https://", "http//hcloud.example.com", ":",
		"https://hcloud.example.com/v1?debug=1", "https://hcloud.example.com/v1#top",
		"https://hcloud.example.com/v1?", "https://hcloud.example.com/v1#", "https://:443")
}

func TestHCloudEndpointWithCredentialsIsRejectedWithoutShowingThem(t *testing.T) {
	t.Parallel()

	_, err := loadWithToken(t, "--hcloud-endpoint=https://robotlb:s3cret@hcloud.example.com")
	requireRejected(t, err, "hcloud-endpoint", "ROBOTLB_HCLOUD_ENDPOINT")
	assert.NotContains(t, err.Error(), "s3cret")
}

// The lease is an object name in the namespace.
func TestLeaderElectionIDThatIsNotADNSSubdomainIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "leader-election-id", "ROBOTLB_LEADER_ELECTION_ID",
		"", "Robotlb", "robotlb_leader", "-robotlb", "robotlb.", strings.Repeat("l", 254))
}

func TestLeaderElectionNamespaceThatIsNotADNSLabelIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "leader-election-namespace", "ROBOTLB_LEADER_ELECTION_NAMESPACE",
		"Bad_NS", "kube.system", "-robotlb", "robotlb-", strings.Repeat("n", 64))
}

// An empty namespace is the controller's own.
func TestLeaderElectionNamespaceIsEmptyOrADNSLabel(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "robotlb", "kube-system", strings.Repeat("n", 63)} {
		assertAccepts(t, "leader-election-namespace", value, value, func(cfg *config.Config) any { return cfg.LeaderElectionNamespace })
	}
}

func TestUnknownLogLevelIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "log-level", "ROBOTLB_LOG_LEVEL", "verbose", "warning", "6", "-1")
}

func TestUnknownLogFormatIsRejected(t *testing.T) {
	t.Parallel()

	assertRejectsFlagValues(t, "log-format", "ROBOTLB_LOG_FORMAT", "yaml", "JSON", "")
}

// Every rejected setting is reported at once, not only the first.
func TestEveryRejectedSettingIsReported(t *testing.T) {
	t.Parallel()

	_, err := loadWithToken(t, "--resync-interval=0", "--default-ip-mode=vip")
	requireRejected(t, err, "resync-interval", "ROBOTLB_RESYNC_INTERVAL")
	requireRejected(t, err, "default-ip-mode", "ROBOTLB_DEFAULT_IP_MODE")
}

func TestHCloudTokenIsNotInConfigurationErrors(t *testing.T) {
	t.Parallel()

	_, err := loadWithToken(t, "--resync-interval=0", "--cluster-name=Prod", "--default-lb-retries=abc", "--log-level=x")
	require.Error(t, err)

	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.NotContains(t, fmt.Sprintf(verb, err), token, verb)
	}
}

func TestHCloudTokenIsNotInFormattedOrLoggedConfiguration(t *testing.T) {
	t.Parallel()

	cfg, err := loadWithToken(t)
	require.NoError(t, err)
	require.Equal(t, token, string(cfg.HCloudToken), "the token itself must stay readable")

	var out bytes.Buffer

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		fmt.Fprintf(&out, verb+"\n", cfg)
		fmt.Fprintf(&out, verb+"\n", *cfg)
		fmt.Fprintf(&out, verb+"\n", cfg.HCloudToken)
	}

	// The JSON handler encodes a struct with encoding/json.
	slog.New(slog.NewJSONHandler(&out, nil)).Info("config", "config", cfg, "token", cfg.HCloudToken)
	slog.New(slog.NewTextHandler(&out, nil)).Info("config", "config", cfg, "token", cfg.HCloudToken)

	assert.NotContains(t, out.String(), token)
	assert.Contains(t, out.String(), "[redacted]")
}

func TestParseIPModeAcceptsVIPAndProxy(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]corev1.LoadBalancerIPMode{
		"VIP":   corev1.LoadBalancerIPModeVIP,
		"Proxy": corev1.LoadBalancerIPModeProxy,
	} {
		got, err := config.ParseIPMode(value)
		require.NoError(t, err, value)
		assert.Equal(t, want, got)
	}
}

func TestParseIPModeRejectsAnyOtherSpelling(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"vip", "PROXY", "Vip ", "LoadBalancer", ""} {
		_, err := config.ParseIPMode(value)
		require.Error(t, err, value)
		assert.Contains(t, err.Error(), "VIP", "the error lists the accepted values")
		assert.Contains(t, err.Error(), "Proxy", "the error lists the accepted values")
	}
}

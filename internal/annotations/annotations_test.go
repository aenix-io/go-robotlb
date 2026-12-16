package annotations_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/targets"
)

// defaults is a configuration whose values differ from the flag defaults
// wherever that tells a default from a hard-coded value.
func defaults() *config.Config {
	return &config.Config{
		DynamicNodeSelector:       true,
		DefaultLBRetries:          4,
		DefaultLBTimeout:          7 * time.Second,
		DefaultLBInterval:         20 * time.Second,
		DefaultLBLocation:         "fsn1",
		DefaultLBType:             "lb21",
		DefaultLBAlgorithm:        hetzner.AlgorithmRoundRobin,
		DefaultLBProxyModeEnabled: false,
		DefaultIPMode:             corev1.LoadBalancerIPModeVIP,
		LocalHealthCheck:          config.LocalHealthCheckHealthCheckNodePort,
	}
}

func service(annotationValues map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", Annotations: annotationValues},
		Spec: corev1.ServiceSpec{
			Type:                  corev1.ServiceTypeLoadBalancer,
			ExternalTrafficPolicy: corev1.ServiceExternalTrafficPolicyCluster,
			Ports:                 []corev1.ServicePort{{Name: "http", Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP}},
		},
	}
}

func localService(healthCheckNodePort int32) *corev1.Service {
	svc := service(nil)
	svc.Spec.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyLocal
	svc.Spec.HealthCheckNodePort = healthCheckNodePort

	return svc
}

func parse(t *testing.T, svc *corev1.Service, cfg *config.Config) *annotations.Settings {
	t.Helper()

	settings, err := annotations.Parse(svc, cfg)
	require.NoError(t, err)
	require.NotNil(t, settings)

	return settings
}

func annotated(t *testing.T, key, value string) *annotations.Settings {
	t.Helper()

	return parse(t, service(map[string]string{key: value}), defaults())
}

// healthCheck is the health check of the only listener of settings.
func healthCheck(t *testing.T, settings *annotations.Settings) hetzner.HealthCheck {
	t.Helper()

	require.Len(t, settings.Listeners, 1)

	return settings.Listeners[0].HealthCheck
}

// assertRejected asserts that valid is accepted for the annotation key and
// that each of values is rejected, on the same service, by an error that
// names the key and the value.
func assertRejected(t *testing.T, key, valid string, values ...string) {
	t.Helper()

	assertRejectedWith(t, map[string]string{annotations.Network: "private"}, key, valid, values...)
}

// assertRejectedWith is assertRejected on a service that also carries the
// annotations of base.
func assertRejectedWith(t *testing.T, base map[string]string, key, valid string, values ...string) {
	t.Helper()

	_, err := annotations.Parse(service(merged(base, map[string]string{key: valid})), defaults())
	require.NoError(t, err, "the valid value %q is rejected", valid)

	for _, value := range values {
		t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
			t.Parallel()

			_, err := annotations.Parse(service(merged(base, map[string]string{key: value})), defaults())
			require.Error(t, err)
			assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
			assert.Contains(t, err.Error(), key)
			assert.Contains(t, err.Error(), fmt.Sprintf("%q", value))
		})
	}
}

func tcpCheck(port int) hetzner.HealthCheck {
	return hetzner.HealthCheck{Protocol: hetzner.HealthCheckTCP, Port: port, Interval: 20 * time.Second, Timeout: 7 * time.Second, Retries: 4}
}

func httpCheck(port int) hetzner.HealthCheck {
	return hetzner.HealthCheck{Protocol: hetzner.HealthCheckHTTP, Port: port, Path: "/healthz", Interval: 20 * time.Second, Timeout: 7 * time.Second, Retries: 4}
}

func TestServiceWithoutAnnotationsTakesTheConfiguredDefaults(t *testing.T) {
	t.Parallel()

	assert.Equal(t, &annotations.Settings{
		Location:        "fsn1",
		Type:            "lb21",
		Algorithm:       hetzner.AlgorithmRoundRobin,
		PublicInterface: true,
		IPMode:          corev1.LoadBalancerIPModeVIP,
		Mode:            targets.ModeCluster,
		Listeners:       []hetzner.Service{{ListenPort: 80, DestinationPort: 30080, HealthCheck: tcpCheck(30080)}},
		HTTP:            annotations.HTTP{Protocol: annotations.ProtocolTCP},
	}, parse(t, service(nil), defaults()))
}

func TestAnnotationsOverrideTheConfiguredDefaults(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"

	settings := parse(t, service(map[string]string{
		annotations.Balancer:        "shop-web",
		annotations.NodeSelector:    "role=edge",
		annotations.CheckInterval:   "30",
		annotations.Timeout:         "5",
		annotations.Retries:         "2",
		annotations.ProxyMode:       "true",
		annotations.Network:         "service-network",
		annotations.PrivateIP:       "10.0.0.5",
		annotations.Location:        "nbg1",
		annotations.BalancerType:    "lb31",
		annotations.Algorithm:       "least-connections",
		annotations.IPMode:          "VIP",
		annotations.PublicInterface: "false",
	}), cfg)

	require.NotNil(t, settings.Selector)
	assert.Equal(t, "role=edge", settings.Selector.String())
	assert.Equal(t, "shop-web", settings.Name)
	assert.Equal(t, "nbg1", settings.Location)
	assert.Equal(t, "lb31", settings.Type)
	assert.Equal(t, hetzner.AlgorithmLeastConnections, settings.Algorithm)
	assert.Equal(t, "service-network", settings.Network)
	assert.Equal(t, "10.0.0.5", settings.PrivateIP)
	assert.False(t, settings.PublicInterface)
	assert.True(t, settings.ProxyProtocol)
	assert.Equal(t, corev1.LoadBalancerIPModeVIP, settings.IPMode)
	assert.Equal(t, []hetzner.Service{{
		ListenPort:      80,
		DestinationPort: 30080,
		ProxyProtocol:   true,
		HealthCheck:     hetzner.HealthCheck{Protocol: hetzner.HealthCheckTCP, Port: 30080, Interval: 30 * time.Second, Timeout: 5 * time.Second, Retries: 2},
	}}, settings.Listeners)
}

func TestHealthCheckIntervalAnnotationIsThreeToSixtySeconds(t *testing.T) {
	t.Parallel()

	base := map[string]string{annotations.Timeout: "1"}

	for value, want := range map[string]time.Duration{"3": 3 * time.Second, "60": time.Minute, "010": 10 * time.Second} {
		settings := parse(t, service(merged(base, map[string]string{annotations.CheckInterval: value})), defaults())
		assert.Equal(t, want, healthCheck(t, settings).Interval, value)
	}

	assertRejectedWith(t, base, annotations.CheckInterval, "15", "2", "61", "0", "-5", "", "abc", "15s", "1.5", " 15", "0x10")
}

func TestHealthCheckTimeoutAnnotationIsOneToSixtySeconds(t *testing.T) {
	t.Parallel()

	base := map[string]string{annotations.CheckInterval: "60"}

	for value, want := range map[string]time.Duration{"1": time.Second, "60": time.Minute} {
		settings := parse(t, service(merged(base, map[string]string{annotations.Timeout: value})), defaults())
		assert.Equal(t, want, healthCheck(t, settings).Timeout, value)
	}

	assertRejectedWith(t, base, annotations.Timeout, "10", "0", "61", "", "10s")
}

func TestHealthCheckTimingAnnotationsKeepIntervalAtLeastTimeout(t *testing.T) {
	t.Parallel()

	t.Run("interval equals timeout", func(t *testing.T) {
		t.Parallel()

		check := healthCheck(t, parse(t, service(map[string]string{annotations.CheckInterval: "10", annotations.Timeout: "10"}), defaults()))
		assert.Equal(t, 10*time.Second, check.Interval)
		assert.Equal(t, 10*time.Second, check.Timeout)
	})

	for _, test := range []struct {
		name     string
		values   map[string]string
		rejected string
		reason   string
		// notNamed is an annotation of the service the error must not name.
		notNamed string
	}{
		{
			name:     "interval below configured timeout",
			values:   map[string]string{annotations.CheckInterval: "5"},
			rejected: annotations.CheckInterval, reason: "must be at least the timeout of 7 seconds",
		},
		{
			name:     "interval below annotated timeout",
			values:   map[string]string{annotations.CheckInterval: "5", annotations.Timeout: "60"},
			rejected: annotations.CheckInterval, reason: "must be at least the timeout of 60 seconds", notNamed: annotations.Timeout,
		},
		{
			name:     "timeout above configured interval",
			values:   map[string]string{annotations.Timeout: "21"},
			rejected: annotations.Timeout, reason: "must be at most the interval of 20 seconds",
		},
		{
			name:     "interval against a refused timeout",
			values:   map[string]string{annotations.CheckInterval: "5", annotations.Timeout: "61"},
			rejected: annotations.Timeout, notNamed: annotations.CheckInterval,
		},
		{
			name:     "timeout against a refused interval",
			values:   map[string]string{annotations.CheckInterval: "abc", annotations.Timeout: "21"},
			rejected: annotations.CheckInterval, notNamed: annotations.Timeout,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := annotations.Parse(service(merged(test.values, map[string]string{annotations.Retries: "6"})), defaults())
			require.Error(t, err)
			assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
			assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q", test.rejected, test.values[test.rejected]))
			assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q", annotations.Retries, "6"))
			assert.Contains(t, err.Error(), test.reason)

			if test.notNamed != "" {
				assert.NotContains(t, err.Error(), test.notNamed+": ")
			}
		})
	}
}

func TestHealthCheckRetriesAnnotationIsOneToFive(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]int{"1": 1, "5": 5} {
		assert.Equal(t, want, healthCheck(t, annotated(t, annotations.Retries, value)).Retries, value)
	}

	assertRejected(t, annotations.Retries, "3", "0", "6", "", "three")
}

func TestProxyModeAnnotationIsExactlyTrueOrFalse(t *testing.T) {
	t.Parallel()

	assert.True(t, annotated(t, annotations.ProxyMode, "true").ProxyProtocol)

	cfg := defaults()
	cfg.DefaultLBProxyModeEnabled = true
	assert.False(t, parse(t, service(map[string]string{annotations.ProxyMode: "false"}), cfg).ProxyProtocol)

	assertRejected(t, annotations.ProxyMode, "true", "True", "TRUE", "1", "0", "yes", "")
}

func TestProxyModeDefaultAppliesToEveryListener(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultLBProxyModeEnabled = true

	svc := service(nil)
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "https", Port: 443, NodePort: 30443, Protocol: corev1.ProtocolTCP})

	settings := parse(t, svc, cfg)
	assert.True(t, settings.ProxyProtocol)
	require.Len(t, settings.Listeners, 2)
	assert.True(t, settings.Listeners[0].ProxyProtocol)
	assert.True(t, settings.Listeners[1].ProxyProtocol)
}

func TestAlgorithmAnnotationIsRoundRobinOrLeastConnections(t *testing.T) {
	t.Parallel()

	assert.Equal(t, hetzner.AlgorithmRoundRobin, annotated(t, annotations.Algorithm, "round-robin").Algorithm)
	assert.Equal(t, hetzner.AlgorithmLeastConnections, annotated(t, annotations.Algorithm, "least-connections").Algorithm)

	assertRejected(t, annotations.Algorithm, "round-robin", "round_robin", "Round-Robin", "random", "")
}

func TestIPModeAnnotationIsVIPOrProxyCaseSensitive(t *testing.T) {
	t.Parallel()

	assert.Equal(t, corev1.LoadBalancerIPModeProxy, annotated(t, annotations.IPMode, "Proxy").IPMode)

	cfg := defaults()
	cfg.DefaultIPMode = corev1.LoadBalancerIPModeProxy
	assert.Equal(t, corev1.LoadBalancerIPModeVIP, parse(t, service(map[string]string{annotations.IPMode: "VIP"}), cfg).IPMode)

	assertRejected(t, annotations.IPMode, "VIP", "vip", "proxy", "PROXY", "")
}

func TestIPModeAnnotationWinsOverProxyProtocol(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(map[string]string{annotations.ProxyMode: "true", annotations.IPMode: "VIP"}), defaults())
	assert.True(t, settings.ProxyProtocol)
	assert.Equal(t, corev1.LoadBalancerIPModeVIP, settings.IPMode)
}

func TestProxyProtocolWithoutIPModeAnnotationMeansProxyIPMode(t *testing.T) {
	t.Parallel()

	assert.Equal(t, corev1.LoadBalancerIPModeProxy, annotated(t, annotations.ProxyMode, "true").IPMode)

	cfg := defaults()
	cfg.DefaultLBProxyModeEnabled = true
	assert.Equal(t, corev1.LoadBalancerIPModeProxy, parse(t, service(nil), cfg).IPMode)
}

func TestWithoutProxyProtocolOrIPModeAnnotationTheConfiguredIPModeApplies(t *testing.T) {
	t.Parallel()

	for _, mode := range []corev1.LoadBalancerIPMode{corev1.LoadBalancerIPModeVIP, corev1.LoadBalancerIPModeProxy} {
		cfg := defaults()
		cfg.DefaultIPMode = mode
		assert.Equal(t, mode, parse(t, service(nil), cfg).IPMode)
	}
}

func TestLocationTypeAndBalancerNameAnnotationsAreTakenVerbatim(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "ash", annotated(t, annotations.Location, "ash").Location)
	assert.Equal(t, "lb11", annotated(t, annotations.BalancerType, "lb11").Type)
	assert.Equal(t, "Shop Web.lb", annotated(t, annotations.Balancer, "Shop Web.lb").Name)
}

func TestEmptyLocationTypeOrBalancerNameAnnotationIsRejected(t *testing.T) {
	t.Parallel()

	assertRejected(t, annotations.Location, "fsn1", "")
	assertRejected(t, annotations.BalancerType, "lb11", "")
	assertRejected(t, annotations.Balancer, "shop-web", "")
}

func TestNodeSelectorAnnotationIsALabelSelector(t *testing.T) {
	t.Parallel()

	selector := annotated(t, annotations.NodeSelector, "role=edge,zone in (fsn1,nbg1),!excluded").Selector
	require.NotNil(t, selector)
	assert.True(t, selector.Matches(labels.Set{"role": "edge", "zone": "nbg1"}))
	assert.False(t, selector.Matches(labels.Set{"role": "edge", "zone": "hel1"}))
	assert.False(t, selector.Matches(labels.Set{"role": "edge", "zone": "fsn1", "excluded": ""}))

	assertRejected(t, annotations.NodeSelector, "role=edge", "role=(", "role in edge", "=edge")
}

func TestEmptyNodeSelectorAnnotationSelectsEveryNode(t *testing.T) {
	t.Parallel()

	nonEmpty := annotated(t, annotations.NodeSelector, "role=edge").Selector
	require.False(t, nonEmpty == nil || nonEmpty.Empty(), "a non-empty selector selects every node")

	selector := annotated(t, annotations.NodeSelector, "").Selector
	assert.True(t, selector == nil || selector.Empty(), "selector %v", selector)
}

func TestNetworkAnnotationNamesThePrivateNetwork(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"

	settings := parse(t, service(map[string]string{annotations.Network: "service-network"}), cfg)
	assert.Equal(t, "service-network", settings.Network)
	assert.True(t, settings.Private())
}

func TestConfiguredNetworkAppliesWithoutNetworkAnnotation(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"

	settings := parse(t, service(nil), cfg)
	assert.Equal(t, "default-network", settings.Network)
	assert.True(t, settings.Private())
}

func TestEmptyNetworkAnnotationTurnsTheConfiguredNetworkOff(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"

	require.Equal(t, "10.0.0.5", parse(t, service(map[string]string{annotations.PrivateIP: "10.0.0.5"}), cfg).PrivateIP, "the configured network does not apply")

	settings := parse(t, service(map[string]string{annotations.Network: "", annotations.PrivateIP: "10.0.0.5"}), cfg)
	assert.Empty(t, settings.Network)
	assert.Empty(t, settings.PrivateIP)
	assert.False(t, settings.Private())
}

func TestWithoutANetworkTheBalancerTargetsPublicAddresses(t *testing.T) {
	t.Parallel()

	require.True(t, parse(t, service(map[string]string{annotations.Network: "service-network"}), defaults()).Private(), "a network is not private")

	settings := parse(t, service(nil), defaults())
	assert.Empty(t, settings.Network)
	assert.False(t, settings.Private())
}

func TestPrivateIPAnnotationIsAnIPv4AddressInTheNetwork(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"
	assert.Equal(t, "10.0.0.5", parse(t, service(map[string]string{annotations.PrivateIP: "10.0.0.5"}), cfg).PrivateIP)

	assertRejected(t, annotations.PrivateIP, "10.0.0.5", "10.0.0.256", "2001:db8::5", "lb.example.com", "10.0.0.5/32", "")
}

func TestPrivateIPAnnotationIsIgnoredWithoutANetwork(t *testing.T) {
	t.Parallel()

	inNetwork := service(map[string]string{annotations.PrivateIP: "10.0.0.5", annotations.Network: "service-network"})
	require.Equal(t, "10.0.0.5", parse(t, inNetwork, defaults()).PrivateIP, "the private IP is ignored in a network")

	for _, value := range []string{"10.0.0.5", "not an address"} {
		settings := parse(t, service(map[string]string{annotations.PrivateIP: value}), defaults())
		assert.Empty(t, settings.PrivateIP, value)
	}
}

func TestPublicInterfaceIsOnByDefault(t *testing.T) {
	t.Parallel()

	assert.True(t, parse(t, service(nil), defaults()).PublicInterface)

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"
	assert.True(t, parse(t, service(nil), cfg).PublicInterface)
	assert.True(t, parse(t, service(map[string]string{annotations.PublicInterface: "true"}), defaults()).PublicInterface)
}

func TestPublicInterfaceCanBeTurnedOffInANetwork(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(map[string]string{annotations.PublicInterface: "false", annotations.Network: "service-network"}), defaults())
	assert.False(t, settings.PublicInterface)

	cfg := defaults()
	cfg.DefaultNetwork = "default-network"
	assert.False(t, parse(t, service(map[string]string{annotations.PublicInterface: "false"}), cfg).PublicInterface)
}

func TestTurningThePublicInterfaceOffWithoutANetworkIsRejected(t *testing.T) {
	t.Parallel()

	disabled := defaults()
	disabled.DefaultNetwork = "default-network"

	_, err := annotations.Parse(service(map[string]string{annotations.PublicInterface: "false", annotations.Network: "service-network"}), defaults())
	require.NoError(t, err, "turning the public interface off in a network is rejected")

	for name, c := range map[string]struct {
		annotations map[string]string
		cfg         *config.Config
	}{
		"no network":                      {map[string]string{annotations.PublicInterface: "false"}, defaults()},
		"default network turned off":      {map[string]string{annotations.PublicInterface: "false", annotations.Network: ""}, disabled},
		"empty network without a default": {map[string]string{annotations.PublicInterface: "false", annotations.Network: ""}, defaults()},
	} {
		_, err := annotations.Parse(service(c.annotations), c.cfg)
		require.Error(t, err, name)
		assert.True(t, errors.Is(err, annotations.ErrInvalid), "%s: not marked invalid: %v", name, err)
		assert.Contains(t, err.Error(), annotations.PublicInterface+`: "false": needs a private network`, name)
	}
}

func TestPublicInterfaceAnnotationIsExactlyTrueOrFalse(t *testing.T) {
	t.Parallel()

	assertRejected(t, annotations.PublicInterface, "false", "False", "0", "no", "")

	_, err := annotations.Parse(service(map[string]string{annotations.PublicInterface: "no"}), defaults())
	require.Error(t, err)
	assert.Contains(t, err.Error(), annotations.PublicInterface+`: "no"`)
	assert.Contains(t, err.Error(), "not a boolean")
	assert.Equal(t, 1, strings.Count(err.Error(), annotations.PublicInterface), "an invalid value is reported more than once: %v", err)
}

func TestEveryInvalidAnnotationIsReported(t *testing.T) {
	t.Parallel()

	invalid := map[string]string{
		annotations.Balancer:        "",
		annotations.NodeSelector:    "role=(",
		annotations.CheckInterval:   "2",
		annotations.Timeout:         "61",
		annotations.Retries:         "6",
		annotations.ProxyMode:       "yes",
		annotations.Network:         "private",
		annotations.PrivateIP:       "10.0.0.256",
		annotations.Location:        "",
		annotations.BalancerType:    "",
		annotations.Algorithm:       "random",
		annotations.IPMode:          "vip",
		annotations.PublicInterface: "no",
	}

	valid := map[string]string{
		annotations.Balancer:        "shop-web",
		annotations.NodeSelector:    "role=edge",
		annotations.CheckInterval:   "15",
		annotations.Timeout:         "10",
		annotations.Retries:         "3",
		annotations.ProxyMode:       "true",
		annotations.Network:         "private",
		annotations.PrivateIP:       "10.0.0.5",
		annotations.Location:        "fsn1",
		annotations.BalancerType:    "lb11",
		annotations.Algorithm:       "round-robin",
		annotations.IPMode:          "VIP",
		annotations.PublicInterface: "false",
	}
	require.Equal(t, len(invalid), len(valid))

	_, err := annotations.Parse(service(valid), defaults())
	require.NoError(t, err, "the same annotations with valid values are rejected")

	_, err = annotations.Parse(service(invalid), defaults())
	require.Error(t, err)
	assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)

	for key, value := range invalid {
		if key == annotations.Network {
			continue
		}

		assert.Contains(t, err.Error(), key+": "+fmt.Sprintf("%q", value))
	}
}

func TestTargetsModeFollowsTheExternalTrafficPolicy(t *testing.T) {
	t.Parallel()

	for policy, want := range map[corev1.ServiceExternalTrafficPolicy]targets.Mode{
		corev1.ServiceExternalTrafficPolicyLocal:   targets.ModeLocal,
		corev1.ServiceExternalTrafficPolicyCluster: targets.ModeCluster,
		"": targets.ModeCluster,
	} {
		svc := service(nil)
		svc.Spec.ExternalTrafficPolicy = policy
		assert.Equal(t, want, parse(t, svc, defaults()).Mode, "policy %q", policy)
	}
}

func TestWithoutDynamicNodeSelectorTargetsAreChosenByTheSelectorOnly(t *testing.T) {
	t.Parallel()

	cfg := defaults()
	cfg.DynamicNodeSelector = false

	for _, policy := range []corev1.ServiceExternalTrafficPolicy{corev1.ServiceExternalTrafficPolicyLocal, corev1.ServiceExternalTrafficPolicyCluster} {
		svc := service(nil)
		svc.Spec.ExternalTrafficPolicy = policy
		assert.Equal(t, targets.ModeSelectorOnly, parse(t, svc, cfg).Mode, "policy %q", policy)
	}
}

func TestEachTCPPortBecomesAListenerForwardingToItsNodePort(t *testing.T) {
	t.Parallel()

	svc := service(nil)
	svc.Spec.Ports = []corev1.ServicePort{
		{Name: "https", Port: 443, NodePort: 30443, Protocol: corev1.ProtocolTCP},
		{Name: "http", Port: 80, NodePort: 30080},
	}

	settings := parse(t, svc, defaults())
	assert.Equal(t, []hetzner.Service{
		{ListenPort: 443, DestinationPort: 30443, HealthCheck: tcpCheck(30443)},
		{ListenPort: 80, DestinationPort: 30080, HealthCheck: tcpCheck(30080)},
	}, settings.Listeners)
	assert.Empty(t, settings.PortErrors)
}

func portError(port int32, protocol corev1.Protocol, code string) corev1.PortStatus {
	return corev1.PortStatus{Port: port, Protocol: protocol, Error: &code}
}

func TestPortsThatCannotBeExposedGetAPortErrorInsteadOfAListener(t *testing.T) {
	t.Parallel()

	svc := service(nil)
	svc.Spec.Ports = []corev1.ServicePort{
		{Name: "dns", Port: 53, NodePort: 30053, Protocol: corev1.ProtocolUDP},
		{Name: "http", Port: 80, NodePort: 30080, Protocol: corev1.ProtocolTCP},
		{Name: "sig", Port: 3868, NodePort: 31868, Protocol: corev1.ProtocolSCTP},
		{Name: "admin", Port: 8080, Protocol: corev1.ProtocolTCP},
		{Name: "metrics", Port: 9090},
	}

	settings := parse(t, svc, defaults())
	assert.Equal(t, []hetzner.Service{{ListenPort: 80, DestinationPort: 30080, HealthCheck: tcpCheck(30080)}}, settings.Listeners)
	assert.Equal(t, []corev1.PortStatus{
		portError(53, corev1.ProtocolUDP, annotations.PortErrorProtocolNotSupported),
		portError(3868, corev1.ProtocolSCTP, annotations.PortErrorProtocolNotSupported),
		portError(8080, corev1.ProtocolTCP, annotations.PortErrorNodePortNotAllocated),
		portError(9090, corev1.ProtocolTCP, annotations.PortErrorNodePortNotAllocated),
	}, settings.PortErrors)
}

func TestServiceWithoutAnExposablePortHasNoListener(t *testing.T) {
	t.Parallel()

	svc := service(nil)
	svc.Spec.Ports = []corev1.ServicePort{{Name: "dns", Port: 53, NodePort: 30053, Protocol: corev1.ProtocolUDP}}

	withTCP := svc.DeepCopy()
	withTCP.Spec.Ports = append(withTCP.Spec.Ports, corev1.ServicePort{Name: "http", Port: 80, NodePort: 30080})
	require.Len(t, parse(t, withTCP, defaults()).Listeners, 1, "a TCP port next to it is not exposed")

	settings := parse(t, svc, defaults())
	assert.Empty(t, settings.Listeners)
	assert.Equal(t, []corev1.PortStatus{portError(53, corev1.ProtocolUDP, annotations.PortErrorProtocolNotSupported)}, settings.PortErrors)
}

func TestHealthCheckFollowsTheTrafficPolicyAndTheFlags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		svc              *corev1.Service
		localHealthCheck config.LocalHealthCheck
		clusterHealthz   bool
		want             hetzner.HealthCheck
	}{
		{"local checks the health check node port over HTTP", localService(32000), config.LocalHealthCheckHealthCheckNodePort, false, httpCheck(32000)},
		{"local ignores cluster-healthz", localService(32000), config.LocalHealthCheckHealthCheckNodePort, true, httpCheck(32000)},
		{"local without a health check node port checks the node port over TCP", localService(0), config.LocalHealthCheckHealthCheckNodePort, false, tcpCheck(30080)},
		{"local with nodeport checks the node port over TCP", localService(32000), config.LocalHealthCheckNodePort, true, tcpCheck(30080)},
		{"cluster checks the node port over TCP", service(nil), config.LocalHealthCheckHealthCheckNodePort, false, tcpCheck(30080)},
		{"cluster with cluster-healthz checks kube-proxy over HTTP", service(nil), config.LocalHealthCheckNodePort, true, httpCheck(10256)},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			cfg := defaults()
			cfg.LocalHealthCheck = c.localHealthCheck
			cfg.ClusterHealthz = c.clusterHealthz

			assert.Equal(t, c.want, healthCheck(t, parse(t, c.svc, cfg)))
		})
	}
}

func TestHealthCheckTimingAppliesToEveryListener(t *testing.T) {
	t.Parallel()

	svc := localService(32000)
	svc.Annotations = map[string]string{annotations.CheckInterval: "5", annotations.Timeout: "3", annotations.Retries: "1"}
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "https", Port: 443, NodePort: 30443})

	want := hetzner.HealthCheck{Protocol: hetzner.HealthCheckHTTP, Port: 32000, Path: "/healthz", Interval: 5 * time.Second, Timeout: 3 * time.Second, Retries: 1}

	settings := parse(t, svc, defaults())
	require.Len(t, settings.Listeners, 2)
	assert.Equal(t, want, settings.Listeners[0].HealthCheck)
	assert.Equal(t, want, settings.Listeners[1].HealthCheck)
}

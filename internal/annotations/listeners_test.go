package annotations_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// on443 adds to svc a TCP port 443 to node port 30443, which a redirect
// to HTTPS needs.
func on443(svc *corev1.Service) *corev1.Service {
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "https", Port: 443, NodePort: 30443, Protocol: corev1.ProtocolTCP})

	return svc
}

func TestHTTPSettingsApplyToEveryListener(t *testing.T) {
	t.Parallel()

	settings := parse(t, on443(service(map[string]string{
		annotations.ListenerProtocol:   "https",
		annotations.HTTPCertificates:   "web-cert, 4711",
		annotations.HTTPStickySessions: "true",
		annotations.HTTPCookieName:     "ROUTE",
		annotations.HTTPCookieLifetime: "600",
	})), defaults())

	require.Len(t, settings.Listeners, 2)

	for _, listener := range settings.Listeners {
		assert.Equal(t, hetzner.ServiceHTTPS, listener.Protocol, "port %d", listener.ListenPort)
		assert.Equal(t, &hetzner.HTTPOptions{
			Certificates:   []string{"web-cert", "4711"},
			StickySessions: true,
			CookieName:     "ROUTE",
			CookieLifetime: 10 * time.Minute,
		}, listener.HTTP, "port %d", listener.ListenPort)
	}
}

func TestRedirectGoesOnPort443AndPort80ServesPlainHTTP(t *testing.T) {
	t.Parallel()

	svc := on443(service(map[string]string{
		annotations.ListenerProtocol:   "https",
		annotations.HTTPCertificates:   "web-cert",
		annotations.HTTPRedirectHTTP:   "true",
		annotations.HTTPStickySessions: "true",
		annotations.HTTPCookieName:     "ROUTE",
	}))
	svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "alt", Port: 8443, NodePort: 30444, Protocol: corev1.ProtocolTCP})

	listeners := map[int]hetzner.Service{}
	for _, listener := range parse(t, svc, defaults()).Listeners {
		listeners[listener.ListenPort] = listener
	}

	require.Len(t, listeners, 3)

	assert.Equal(t, hetzner.ServiceHTTPS, listeners[443].Protocol)
	assert.Equal(t, &hetzner.HTTPOptions{Certificates: []string{"web-cert"}, RedirectHTTP: true, StickySessions: true, CookieName: "ROUTE"}, listeners[443].HTTP)

	assert.Equal(t, hetzner.ServiceHTTPS, listeners[8443].Protocol)
	assert.Equal(t, &hetzner.HTTPOptions{Certificates: []string{"web-cert"}, StickySessions: true, CookieName: "ROUTE"}, listeners[8443].HTTP)

	assert.Equal(t, hetzner.ServiceHTTP, listeners[80].Protocol, "port 80 kept the protocol the redirect replaces")
	assert.Equal(t, &hetzner.HTTPOptions{StickySessions: true, CookieName: "ROUTE"}, listeners[80].HTTP)
	assert.Equal(t, 30080, listeners[80].DestinationPort)
}

func TestRedirectWithoutAPort443IsRefused(t *testing.T) {
	t.Parallel()

	redirect := map[string]string{annotations.ListenerProtocol: "https", annotations.HTTPCertificates: "web-cert", annotations.HTTPRedirectHTTP: "true"}

	only8443 := service(redirect)
	only8443.Spec.Ports[0].Port = 8443

	udp443 := on443(service(redirect))
	udp443.Spec.Ports[1].Protocol = corev1.ProtocolUDP

	unallocated443 := on443(service(redirect))
	unallocated443.Spec.Ports[1].NodePort = 0

	for name, svc := range map[string]*corev1.Service{
		"port 80 only": service(redirect), "port 8443 only": only8443,
		"port 443 over UDP": udp443, "port 443 without a node port": unallocated443,
	} {
		_, err := annotations.Parse(svc, defaults())
		require.Error(t, err, name)
		assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
		assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q: needs a TCP port 443 with a node port", annotations.HTTPRedirectHTTP, "true"), name)
	}

	_, err := annotations.Parse(on443(service(redirect)), defaults())
	require.NoError(t, err)

	_, err = annotations.Parse(service(merged(redirect, map[string]string{annotations.Retries: "many"})), defaults())
	require.Error(t, err)
	assert.Contains(t, err.Error(), annotations.Retries, "the other invalid setting is not reported")
	assert.Contains(t, err.Error(), "needs a TCP port 443 with a node port", "the redirect is not reported with the other invalid setting")
}

func TestHTTPListenerTakesStickySessionsWithoutCertificates(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(map[string]string{
		annotations.ListenerProtocol:   "http",
		annotations.HTTPStickySessions: "true",
	}), defaults())

	require.Len(t, settings.Listeners, 1)
	assert.Equal(t, hetzner.ServiceHTTP, settings.Listeners[0].Protocol)
	assert.Equal(t, &hetzner.HTTPOptions{StickySessions: true}, settings.Listeners[0].HTTP)
}

func TestHTTPSListenerWithManagedDomainsNamesNoCertificateOfItsOwn(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(map[string]string{
		annotations.ListenerProtocol:              "https",
		annotations.HTTPManagedCertificateDomains: "shop.example.com, *.shop.example.com",
	}), defaults())

	require.Len(t, settings.Listeners, 1)
	assert.Equal(t, hetzner.ServiceHTTPS, settings.Listeners[0].Protocol)
	require.NotNil(t, settings.Listeners[0].HTTP)
	assert.Empty(t, settings.Listeners[0].HTTP.Certificates)
	assert.Equal(t, []string{"shop.example.com", "*.shop.example.com"}, settings.HTTP.ManagedCertificateDomains)
}

func TestTCPListenersCarryNoHTTPOptions(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(nil), defaults())

	require.Len(t, settings.Listeners, 1)
	assert.Empty(t, settings.Listeners[0].Protocol)
	assert.Nil(t, settings.Listeners[0].HTTP)
}

func TestCheckOverrideAppliesToEveryListenerOnItsNodePort(t *testing.T) {
	t.Parallel()

	timing := hetzner.HealthCheck{Interval: 20 * time.Second, Timeout: 7 * time.Second, Retries: 4}

	for name, c := range map[string]struct {
		annotations map[string]string
		want        func(port int) hetzner.HealthCheck
	}{
		"http with its options": {
			map[string]string{
				annotations.CheckProtocol:    "http",
				annotations.CheckPath:        "/ready",
				annotations.CheckDomain:      "shop.example.com",
				annotations.CheckStatusCodes: "200,204",
			},
			func(port int) hetzner.HealthCheck {
				check := timing
				check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, port, "/ready"
				check.HTTP = &hetzner.HTTPCheck{Domain: "shop.example.com", StatusCodes: []string{"200", "204"}}

				return check
			},
		},
		"https is http with TLS on the API's default path": {
			map[string]string{annotations.CheckProtocol: "https"},
			func(port int) hetzner.HealthCheck {
				check := timing
				check.Protocol, check.Port, check.Path = hetzner.HealthCheckHTTP, port, "/"
				check.HTTP = &hetzner.HTTPCheck{TLS: true}

				return check
			},
		},
		"tcp": {
			map[string]string{annotations.CheckProtocol: "tcp"},
			func(port int) hetzner.HealthCheck {
				check := timing
				check.Protocol, check.Port = hetzner.HealthCheckTCP, port

				return check
			},
		},
	} {
		settings := parse(t, on443(service(c.annotations)), withClusterHealthz())
		require.Len(t, settings.Listeners, 2, name)

		for _, listener := range settings.Listeners {
			assert.Equal(t, c.want(listener.DestinationPort), listener.HealthCheck, "%s, port %d", name, listener.ListenPort)
		}
	}
}

func TestCheckSettingsNeedAnExplicitCheckProtocol(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]string{
		annotations.CheckPath:        "/ready",
		annotations.CheckDomain:      "shop.example.com",
		annotations.CheckStatusCodes: "2??",
	} {
		for name, automaticHTTP := range map[string]*corev1.Service{
			"kube-proxy healthz":     service(map[string]string{key: value}),
			"health check node port": localServiceOn(32000)(map[string]string{key: value}),
		} {
			cfg := defaults()
			if name == "kube-proxy healthz" {
				cfg = withClusterHealthz()
			}

			_, err := annotations.Parse(automaticHTTP, cfg)
			require.Error(t, err, "%s on an automatic HTTP check (%s)", key, name)
			assert.Contains(t, err.Error(), key)
			assert.Contains(t, err.Error(), annotations.CheckProtocol)
		}
	}
}

func TestAutomaticHTTPCheckKeepsHealthz(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "/healthz", healthCheck(t, parse(t, service(nil), withClusterHealthz())).Path)
	assert.Equal(t, "/healthz", healthCheck(t, parse(t, localService(32000), defaults())).Path)
}

func TestUnknownRobotlbAnnotationsAreIgnored(t *testing.T) {
	t.Parallel()

	// lb-check-protocol https alone means TLS, so robotlb/lb-check-tls is no
	// setting.
	for _, key := range []string{"robotlb/lb-check-tls", "robotlb/not-a-setting"} {
		settings := parse(t, service(map[string]string{key: "yes"}), defaults())
		assert.Equal(t, parse(t, service(nil), defaults()), settings, key)
	}
}

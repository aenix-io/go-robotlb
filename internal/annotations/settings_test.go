package annotations_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// merged is the union of sets, a later set winning on a shared key.
func merged(sets ...map[string]string) map[string]string {
	union := map[string]string{}
	for _, set := range sets {
		maps.Copy(union, set)
	}

	return union
}

var (
	httpsWithCertificate = map[string]string{annotations.ListenerProtocol: "https", annotations.HTTPCertificates: "4711"}
	stickyHTTP           = map[string]string{annotations.ListenerProtocol: "http", annotations.HTTPStickySessions: "true"}
)

// assertNeeds asserts that accepted parses under cfg and that rejected,
// which lacks what key needs, is rejected for key and its value by an error
// that names each of needs.
func assertNeeds(t *testing.T, accepted, rejected *corev1.Service, cfg *config.Config, key string, needs ...string) {
	t.Helper()

	_, err := annotations.Parse(accepted, cfg)
	require.NoError(t, err, "accepted: %v", accepted.Annotations)

	_, err = annotations.Parse(rejected, cfg)
	require.Error(t, err, "rejected: %v", rejected.Annotations)
	assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
	assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q: ", key, rejected.Annotations[key]))

	for _, need := range needs {
		assert.Contains(t, err.Error(), need)
	}
}

func TestListenerProtocolAnnotationIsTCPHTTPOrHTTPS(t *testing.T) {
	t.Parallel()

	assert.Equal(t, annotations.ProtocolTCP, annotated(t, annotations.ListenerProtocol, "tcp").HTTP.Protocol)
	assert.Equal(t, annotations.ProtocolHTTP, annotated(t, annotations.ListenerProtocol, "http").HTTP.Protocol)
	assert.Equal(t, annotations.ProtocolHTTPS, parse(t, service(httpsWithCertificate), defaults()).HTTP.Protocol)

	assertRejected(t, annotations.ListenerProtocol, "http", "TCP", "HTTP", "Https", "udp", "", " http")
}

func TestCertificatesAnnotationListsIDsOrNamesSeparatedByCommas(t *testing.T) {
	t.Parallel()

	https := map[string]string{annotations.ListenerProtocol: "https"}

	settings := parse(t, service(merged(https, map[string]string{annotations.HTTPCertificates: " 4711, shop cert ,wildcard"})), defaults())
	assert.Equal(t, []string{"4711", "shop cert", "wildcard"}, settings.HTTP.Certificates)
	assert.Empty(t, settings.HTTP.ManagedCertificateDomains)

	assertRejectedWith(t, https, annotations.HTTPCertificates, "4711", "", " ", "4711,", ",4711", "4711,,wildcard", "4711, ,wildcard")
}

func TestManagedCertificateDomainsAreDNSNamesOrWildcards(t *testing.T) {
	t.Parallel()

	https := map[string]string{annotations.ListenerProtocol: "https"}

	settings := parse(t, service(merged(https, map[string]string{annotations.HTTPManagedCertificateDomains: "example.com, *.example.com,shop.example.com"})), defaults())
	assert.Equal(t, []string{"example.com", "*.example.com", "shop.example.com"}, settings.HTTP.ManagedCertificateDomains)
	assert.Empty(t, settings.HTTP.Certificates)

	assertRejectedWith(t, https, annotations.HTTPManagedCertificateDomains, "example.com",
		"", "Example.com", "example.com.", "exa mple.com", "*", "*.", "*example.com", "shop.*.example.com", "**.example.com",
		"example.com,,shop.example.com", "example.com,")
}

func TestRedirectHTTPAnnotationIsExactlyTrueOrFalse(t *testing.T) {
	t.Parallel()

	assert.True(t, parse(t, on443(service(merged(httpsWithCertificate, map[string]string{annotations.HTTPRedirectHTTP: "true"}))), defaults()).HTTP.RedirectHTTP)
	assert.False(t, parse(t, service(merged(httpsWithCertificate, map[string]string{annotations.HTTPRedirectHTTP: "false"})), defaults()).HTTP.RedirectHTTP)

	assertRejectedWith(t, httpsWithCertificate, annotations.HTTPRedirectHTTP, "false", "True", "1", "yes", "")
}

func TestStickySessionsAnnotationIsExactlyTrueOrFalse(t *testing.T) {
	t.Parallel()

	http := map[string]string{annotations.ListenerProtocol: "http"}

	assert.True(t, parse(t, service(merged(http, map[string]string{annotations.HTTPStickySessions: "true"})), defaults()).HTTP.StickySessions)
	assert.False(t, parse(t, service(merged(http, map[string]string{annotations.HTTPStickySessions: "false"})), defaults()).HTTP.StickySessions)

	assertRejectedWith(t, http, annotations.HTTPStickySessions, "true", "True", "on", "")
}

func TestCookieNameAnnotationIsAToken(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"ROUTE", "lb_route-1.v2"} {
		assert.Equal(t, name, parse(t, service(merged(stickyHTTP, map[string]string{annotations.HTTPCookieName: name})), defaults()).HTTP.CookieName)
	}

	assertRejectedWith(t, stickyHTTP, annotations.HTTPCookieName, "ROUTE", "", "my route", "route;", "route=1", "(route)", "routé", "a,b", `"route"`)
}

func TestCookieLifetimeAnnotationIsSecondsWithinTheAPIsLimits(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]time.Duration{"30": 30 * time.Second, "300": 5 * time.Minute} {
		assert.Equal(t, want, parse(t, service(merged(stickyHTTP, map[string]string{annotations.HTTPCookieLifetime: value})), defaults()).HTTP.CookieLifetime, value)
	}

	assertRejectedWith(t, stickyHTTP, annotations.HTTPCookieLifetime, "300", "0", "-1", "1", "", "5m", "1.5", "0x10", "99999999999")
}

func TestHTTPSWithoutACertificateIsRejected(t *testing.T) {
	t.Parallel()

	https := map[string]string{annotations.ListenerProtocol: "https"}

	_, err := annotations.Parse(service(merged(https, map[string]string{annotations.HTTPManagedCertificateDomains: "example.com"})), defaults())
	require.NoError(t, err, "managed certificate domains are no certificate")

	assertNeeds(t, service(httpsWithCertificate), service(https), defaults(),
		annotations.ListenerProtocol, annotations.HTTPCertificates, annotations.HTTPManagedCertificateDomains)
}

func TestHTTPSWithBothCertificatesAndManagedDomainsIsRejected(t *testing.T) {
	t.Parallel()

	both := merged(httpsWithCertificate, map[string]string{annotations.HTTPManagedCertificateDomains: "example.com"})

	assertNeeds(t, service(httpsWithCertificate), service(both), defaults(), annotations.HTTPManagedCertificateDomains, annotations.HTTPCertificates)
}

func TestCertificatesWithoutHTTPSAreRejected(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]string{annotations.HTTPCertificates: "4711", annotations.HTTPManagedCertificateDomains: "example.com"} {
		accepted := service(map[string]string{annotations.ListenerProtocol: "https", key: value})

		for _, protocol := range []string{"", "tcp", "http"} {
			rejected := map[string]string{key: value}
			if protocol != "" {
				rejected[annotations.ListenerProtocol] = protocol
			}

			assertNeeds(t, accepted, service(rejected), defaults(), key, annotations.ListenerProtocol)
		}
	}
}

func TestRedirectHTTPWithoutHTTPSIsRejected(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"true", "false"} {
		accepted := on443(service(merged(httpsWithCertificate, map[string]string{annotations.HTTPRedirectHTTP: value})))

		for _, protocol := range []string{"", "tcp", "http"} {
			rejected := map[string]string{annotations.HTTPRedirectHTTP: value}
			if protocol != "" {
				rejected[annotations.ListenerProtocol] = protocol
			}

			assertNeeds(t, accepted, service(rejected), defaults(), annotations.HTTPRedirectHTTP, annotations.ListenerProtocol)
		}
	}
}

func TestStickySessionsWithoutHTTPOrHTTPSAreRejected(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"true", "false"} {
		sticky := map[string]string{annotations.HTTPStickySessions: value}

		_, err := annotations.Parse(service(merged(httpsWithCertificate, sticky)), defaults())
		require.NoError(t, err, "sticky sessions %s with https are rejected", value)

		accepted := service(merged(sticky, map[string]string{annotations.ListenerProtocol: "http"}))
		assertNeeds(t, accepted, service(sticky), defaults(), annotations.HTTPStickySessions, annotations.ListenerProtocol)
		assertNeeds(t, accepted, service(merged(sticky, map[string]string{annotations.ListenerProtocol: "tcp"})), defaults(),
			annotations.HTTPStickySessions, annotations.ListenerProtocol)
	}
}

func TestCookieSettingsWithoutStickySessionsAreRejected(t *testing.T) {
	t.Parallel()

	http := map[string]string{annotations.ListenerProtocol: "http"}

	for key, value := range map[string]string{annotations.HTTPCookieName: "ROUTE", annotations.HTTPCookieLifetime: "300"} {
		accepted := service(merged(stickyHTTP, map[string]string{key: value}))

		assertNeeds(t, accepted, service(merged(http, map[string]string{key: value})), defaults(), key, annotations.HTTPStickySessions)
		assertNeeds(t, accepted, service(merged(http, map[string]string{annotations.HTTPStickySessions: "false", key: value})), defaults(),
			key, annotations.HTTPStickySessions)
	}
}

func TestSettingsThatDependOnAnInvalidAnnotationAreNotRejectedAgain(t *testing.T) {
	t.Parallel()

	cases := []struct {
		governing, valid, invalid string
		dependent                 map[string]string
	}{
		{annotations.ListenerProtocol, "https", "ftp", map[string]string{annotations.HTTPCertificates: "4711", annotations.HTTPRedirectHTTP: "false"}},
		{annotations.HTTPStickySessions, "true", "on", map[string]string{annotations.ListenerProtocol: "http", annotations.HTTPCookieName: "ROUTE"}},
		{annotations.CheckProtocol, "https", "udp", map[string]string{annotations.CheckPath: "/ready", annotations.CheckDomain: "app.example.com"}},
	}

	for _, c := range cases {
		_, err := annotations.Parse(service(merged(c.dependent, map[string]string{c.governing: c.valid})), defaults())
		require.NoError(t, err, "%s %q", c.governing, c.valid)

		_, err = annotations.Parse(service(merged(c.dependent, map[string]string{c.governing: c.invalid})), defaults())
		require.Error(t, err, "%s %q", c.governing, c.invalid)
		assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q", c.governing, c.invalid))

		for key := range c.dependent {
			if key != annotations.ListenerProtocol {
				assert.NotContains(t, err.Error(), key, "rejected after %s %q", c.governing, c.invalid)
			}
		}
	}
}

func TestSettingRejectedForItsValueIsNotRejectedAgainForWhatItLacks(t *testing.T) {
	t.Parallel()

	http := map[string]string{annotations.ListenerProtocol: "http"}

	cases := []struct {
		context             map[string]string
		key, valid, invalid string
	}{
		{nil, annotations.HTTPCertificates, "4711", "4711,,cert"},
		{nil, annotations.HTTPManagedCertificateDomains, "example.com", "Example.com"},
		{nil, annotations.HTTPRedirectHTTP, "true", "yes"},
		{nil, annotations.HTTPStickySessions, "true", "on"},
		{http, annotations.HTTPCookieName, "ROUTE", "my route"},
		{http, annotations.HTTPCookieLifetime, "300", "0"},
		{nil, annotations.CheckPath, "/ready", "ready"},
		{nil, annotations.CheckDomain, "app.example.com", "App.example.com"},
		{nil, annotations.CheckStatusCodes, "2??", "20x"},
	}

	for _, c := range cases {
		_, err := annotations.Parse(service(merged(c.context, map[string]string{c.key: c.valid})), defaults())
		require.Error(t, err, "%s %q lacks nothing", c.key, c.valid)
		require.Contains(t, err.Error(), fmt.Sprintf("%s: %q: needs", c.key, c.valid))

		_, err = annotations.Parse(service(merged(c.context, map[string]string{c.key: c.invalid})), defaults())
		require.Error(t, err, "%s %q", c.key, c.invalid)
		assert.Equal(t, 1, strings.Count(err.Error(), c.key+": "), "%s %q is not reported exactly once: %v", c.key, c.invalid, err)
	}
}

func TestCheckProtocolAnnotationIsTCPHTTPOrHTTPS(t *testing.T) {
	t.Parallel()

	for value, want := range map[string]annotations.Protocol{"tcp": annotations.ProtocolTCP, "http": annotations.ProtocolHTTP, "https": annotations.ProtocolHTTPS} {
		assert.Equal(t, want, annotated(t, annotations.CheckProtocol, value).HealthCheck.Protocol, value)
	}

	assertRejected(t, annotations.CheckProtocol, "tcp", "TCP", "Http", "udp", "grpc", "")
}

func TestCheckPathAnnotationStartsWithASlash(t *testing.T) {
	t.Parallel()

	httpCheck := map[string]string{annotations.CheckProtocol: "http"}

	for _, path := range []string{"/", "/ready"} {
		assert.Equal(t, path, parse(t, service(merged(httpCheck, map[string]string{annotations.CheckPath: path})), defaults()).HealthCheck.Path)
	}

	assertRejectedWith(t, httpCheck, annotations.CheckPath, "/ready", "", "ready", " /ready", "healthz/", "/my health", "/ready\t")
}

func TestCheckDomainAnnotationIsADNSName(t *testing.T) {
	t.Parallel()

	httpCheck := map[string]string{annotations.CheckProtocol: "http"}

	assert.Equal(t, "app.example.com", parse(t, service(merged(httpCheck, map[string]string{annotations.CheckDomain: "app.example.com"})), defaults()).HealthCheck.Domain)

	assertRejectedWith(t, httpCheck, annotations.CheckDomain, "app.example.com", "", "App.example.com", "*.example.com", "app example.com", "app.example.com.", "app%2e.example.com", `app\.example.com`)
}

func TestCheckStatusCodesAreThreeDigitsOrQuestionMarks(t *testing.T) {
	t.Parallel()

	httpCheck := map[string]string{annotations.CheckProtocol: "http"}

	settings := parse(t, service(merged(httpCheck, map[string]string{annotations.CheckStatusCodes: "200, 2??,???"})), defaults())
	assert.Equal(t, []string{"200", "2??", "???"}, settings.HealthCheck.StatusCodes)

	assertRejectedWith(t, httpCheck, annotations.CheckStatusCodes, "2??", "", "20", "2000", "2x?", "OK", "200,,300", "200,", "2?? 3??")
}

func withClusterHealthz() *config.Config {
	cfg := defaults()
	cfg.ClusterHealthz = true

	return cfg
}

func withNodePortLocalCheck() *config.Config {
	cfg := defaults()
	cfg.LocalHealthCheck = config.LocalHealthCheckNodePort

	return cfg
}

func clusterService(annotationValues map[string]string) *corev1.Service {
	return service(annotationValues)
}

func localServiceOn(healthCheckNodePort int32) func(map[string]string) *corev1.Service {
	return func(annotationValues map[string]string) *corev1.Service {
		svc := localService(healthCheckNodePort)
		svc.Annotations = annotationValues

		return svc
	}
}

func TestAutomaticHealthCheckIsUnchangedWithoutCheckAnnotations(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		svc  func(map[string]string) *corev1.Service
		cfg  *config.Config
		want func(int) hetzner.HealthCheck
		port int
	}{
		{"health check node port over HTTP", localServiceOn(32000), defaults(), httpCheck, 32000},
		{"kube-proxy over HTTP", clusterService, withClusterHealthz(), httpCheck, 10256},
		{"node port over TCP", clusterService, defaults(), tcpCheck, 30080},
	}

	for _, c := range cases {
		overridden := parse(t, c.svc(map[string]string{annotations.CheckProtocol: "tcp"}), c.cfg)
		require.NotZero(t, overridden.HealthCheck, "%s: the check protocol annotation leaves no trace", c.name)

		settings := parse(t, c.svc(nil), c.cfg)
		assert.Zero(t, settings.HealthCheck, c.name)
		assert.Equal(t, c.want(c.port), healthCheck(t, settings), c.name)
	}
}

// checkProtocols are pairs of robotlb/lb-check-protocol values on one
// service: accepted names http or https, rejected names tcp or nothing,
// which leaves the automatic check, HTTP or not.
var checkProtocols = []struct {
	name               string
	svc                func(map[string]string) *corev1.Service
	cfg                *config.Config
	accepted, rejected string
}{
	{"automatic TCP check, http asked", clusterService, defaults(), "http", ""},
	{"automatic TCP check, https asked", clusterService, defaults(), "https", "tcp"},
	{"local service without a health check node port", localServiceOn(0), defaults(), "http", ""},
	{"local service checked on its node port", localServiceOn(32000), withNodePortLocalCheck(), "https", ""},
	{"automatic HTTP check of the health check node port, http asked", localServiceOn(32000), defaults(), "http", ""},
	{"automatic HTTP check of kube-proxy, https asked", clusterService, withClusterHealthz(), "https", "tcp"},
}

func withCheckProtocol(annotationValues map[string]string, protocol string) map[string]string {
	if protocol == "" {
		return annotationValues
	}

	return merged(annotationValues, map[string]string{annotations.CheckProtocol: protocol})
}

func TestCheckPathDomainAndStatusCodesWithoutAnHTTPCheckAreRejected(t *testing.T) {
	t.Parallel()

	for key, value := range map[string]string{annotations.CheckPath: "/ready", annotations.CheckDomain: "app.example.com", annotations.CheckStatusCodes: "2??"} {
		for _, c := range checkProtocols {
			t.Run(key+"/"+c.name, func(t *testing.T) {
				t.Parallel()

				set := map[string]string{key: value}
				assertNeeds(t, c.svc(withCheckProtocol(set, c.accepted)), c.svc(withCheckProtocol(set, c.rejected)), c.cfg, key, "http or https")
			})
		}
	}
}

func TestPrimaryIPAnnotationsAreAnIDOrAName(t *testing.T) {
	t.Parallel()

	for key, field := range map[string]func(*annotations.Settings) string{
		annotations.PrimaryIPv4: func(s *annotations.Settings) string { return s.PrimaryIPv4 },
		annotations.PrimaryIPv6: func(s *annotations.Settings) string { return s.PrimaryIPv6 },
	} {
		for _, value := range []string{"4711", "ingress-v4", "Shop_IP.1"} {
			assert.Equal(t, value, field(annotated(t, key, value)), "%s %q", key, value)
		}

		assertRejected(t, key, "4711", "", " ", "0", "00", "99999999999999999999", "ingress v4", " 4711", "4711 ", "ingress\tv4")
	}
}

func TestRDNSAnnotationsAreDNSNames(t *testing.T) {
	t.Parallel()

	for key, field := range map[string]func(*annotations.Settings) string{
		annotations.IPv4RDNS: func(s *annotations.Settings) string { return s.IPv4RDNS },
		annotations.IPv6RDNS: func(s *annotations.Settings) string { return s.IPv6RDNS },
	} {
		assert.Equal(t, "lb.example.com", field(annotated(t, key, "lb.example.com")), key)

		assertRejected(t, key, "lb.example.com", "", "LB.example.com", "lb.example.com.", "lb example.com", "*.example.com", "lb_1.example.com")
	}
}

func TestLoadBalancerSourceRangesAreRefusedAsUnenforceable(t *testing.T) {
	t.Parallel()

	svc := service(nil)
	svc.Spec.LoadBalancerSourceRanges = []string{}
	_, err := annotations.Parse(svc, defaults())
	require.NoError(t, err, "empty source ranges are refused")

	svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24", "198.51.100.0/24"}
	_, err = annotations.Parse(svc, defaults())
	require.Error(t, err)
	assert.True(t, errors.Is(err, annotations.ErrSourceRangesUnsupported), "not marked unsupported: %v", err)
	assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
	assert.Contains(t, err.Error(), "spec.loadBalancerSourceRanges")
	assert.Contains(t, err.Error(), `"192.0.2.0/24"`)

	assert.Contains(t, err.Error(), `"198.51.100.0/24"`)

	for _, allowAll := range [][]string{{"0.0.0.0/0"}, {"::/0"}, {"0.0.0.0/0", "::/0"}} {
		open := service(nil)
		open.Spec.LoadBalancerSourceRanges = allowAll
		_, err := annotations.Parse(open, defaults())
		require.Error(t, err, "the allow-all source ranges %q pass", allowAll)
		assert.True(t, errors.Is(err, annotations.ErrSourceRangesUnsupported), "not marked unsupported: %v", err)
	}
}

func TestSourceRangesAnnotationIsRefusedLikeTheSpecField(t *testing.T) {
	t.Parallel()

	for _, unset := range []string{"", " ", "\t\n"} {
		_, err := annotations.Parse(service(map[string]string{corev1.AnnotationLoadBalancerSourceRangesKey: unset}), defaults())
		require.NoError(t, err, "the source ranges annotation %q is refused", unset)
	}

	for _, allowAll := range []string{"0.0.0.0/0", "::/0", "0.0.0.0/0,::/0"} {
		_, err := annotations.Parse(service(map[string]string{corev1.AnnotationLoadBalancerSourceRangesKey: allowAll}), defaults())
		require.Error(t, err, "the allow-all source ranges %q pass", allowAll)
		assert.True(t, errors.Is(err, annotations.ErrSourceRangesUnsupported), "not marked unsupported: %v", err)
	}

	ranges := "192.0.2.0/24, 198.51.100.0/24"
	_, err := annotations.Parse(service(map[string]string{corev1.AnnotationLoadBalancerSourceRangesKey: ranges}), defaults())
	require.Error(t, err)
	assert.True(t, errors.Is(err, annotations.ErrSourceRangesUnsupported), "not marked unsupported: %v", err)
	assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
	assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q", corev1.AnnotationLoadBalancerSourceRangesKey, ranges))
}

func TestEveryInvalidSettingIsReportedTogetherWithTheSourceRanges(t *testing.T) {
	t.Parallel()

	valid := map[string]string{
		annotations.Paused:                           "false",
		annotations.PrimaryIPv4:                      "4711",
		annotations.PrimaryIPv6:                      "ingress-v6",
		annotations.IPv4RDNS:                         "lb.example.com",
		annotations.IPv6RDNS:                         "lb.example.com",
		annotations.ListenerProtocol:                 "https",
		annotations.HTTPCertificates:                 "4711",
		annotations.HTTPRedirectHTTP:                 "true",
		annotations.HTTPStickySessions:               "true",
		annotations.HTTPCookieName:                   "ROUTE",
		annotations.HTTPCookieLifetime:               "300",
		annotations.CheckProtocol:                    "https",
		annotations.CheckPath:                        "/ready",
		annotations.CheckDomain:                      "app.example.com",
		annotations.CheckStatusCodes:                 "2??",
		corev1.AnnotationLoadBalancerSourceRangesKey: "",
	}

	invalid := map[string]string{
		annotations.Paused:                           "yes",
		annotations.PrimaryIPv4:                      "",
		annotations.PrimaryIPv6:                      "ingress v6",
		annotations.IPv4RDNS:                         "LB.example.com",
		annotations.IPv6RDNS:                         "",
		annotations.ListenerProtocol:                 "ftp",
		annotations.HTTPCertificates:                 "4711,,cert",
		annotations.HTTPManagedCertificateDomains:    "Example.com",
		annotations.HTTPRedirectHTTP:                 "1",
		annotations.HTTPStickySessions:               "on",
		annotations.HTTPCookieName:                   "my route",
		annotations.HTTPCookieLifetime:               "0",
		annotations.CheckProtocol:                    "udp",
		annotations.CheckPath:                        "ready",
		annotations.CheckDomain:                      "App.example.com",
		annotations.CheckStatusCodes:                 "20x",
		corev1.AnnotationLoadBalancerSourceRangesKey: "198.51.100.0/24",
	}

	_, err := annotations.Parse(on443(service(valid)), defaults())
	require.NoError(t, err, "the valid settings are rejected")

	svc := service(invalid)
	svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"}

	_, err = annotations.Parse(svc, defaults())
	require.Error(t, err)
	assert.True(t, errors.Is(err, annotations.ErrInvalid), "not marked invalid: %v", err)
	assert.True(t, errors.Is(err, annotations.ErrSourceRangesUnsupported), "not marked unsupported: %v", err)
	assert.Contains(t, err.Error(), "spec.loadBalancerSourceRanges")

	for key, value := range invalid {
		assert.Contains(t, err.Error(), fmt.Sprintf("%s: %q", key, value))
		assert.Equal(t, 1, strings.Count(err.Error(), key+": "), "%s is not reported exactly once: %v", key, err)
	}
}

func TestClientIPSessionAffinityIsAcceptedWithAWarning(t *testing.T) {
	t.Parallel()

	svc := service(nil)
	svc.Spec.SessionAffinity = corev1.ServiceAffinityNone
	assert.Empty(t, parse(t, svc, defaults()).Warnings)

	svc.Spec.SessionAffinity = corev1.ServiceAffinityClientIP
	settings := parse(t, svc, defaults())
	require.Len(t, settings.Warnings, 1)
	assert.Contains(t, settings.Warnings[0], "spec.sessionAffinity")
	assert.Contains(t, settings.Warnings[0], "ClientIP")
}

func TestPausedServiceGetsPausedSettingsWhateverElseItAsks(t *testing.T) {
	t.Parallel()

	settings := parse(t, service(map[string]string{annotations.Paused: "true"}), defaults())
	assert.Equal(t, &annotations.Settings{Paused: true}, settings)

	broken := func(paused string) *corev1.Service {
		svc := service(map[string]string{
			annotations.Paused: paused, annotations.Balancer: "", annotations.ListenerProtocol: "ftp", annotations.CheckPath: "ready",
			corev1.AnnotationLoadBalancerSourceRangesKey: "192.0.2.0/24",
		})
		svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"}
		svc.Spec.SessionAffinity = corev1.ServiceAffinityClientIP

		return svc
	}

	_, err := annotations.Parse(broken("false"), defaults())
	require.Error(t, err, "the service is valid without the pause")

	settings, err = annotations.Parse(broken("true"), defaults())
	require.NoError(t, err)
	assert.Equal(t, &annotations.Settings{Paused: true}, settings)
}

func TestPausedAnnotationIsExactlyTrueOrFalse(t *testing.T) {
	t.Parallel()

	settings := annotated(t, annotations.Paused, "false")
	assert.False(t, settings.Paused)
	assert.Len(t, settings.Listeners, 1)

	assertRejected(t, annotations.Paused, "false", "True", "TRUE", "1", "yes", "")
}

// atTheLimits are settings at the limits of the Hetzner Cloud API: the
// cookie lifetime from 30 seconds to a day, a cookie name of 100
// characters, a check path of 256, a check domain of 128 and 20 status
// codes.
func atTheLimits() map[string]string {
	return merged(stickyHTTP, map[string]string{
		annotations.HTTPCookieLifetime: "86400",
		annotations.HTTPCookieName:     strings.Repeat("r", 100),
		annotations.CheckProtocol:      "http",
		annotations.CheckPath:          "/" + strings.Repeat("p", 255),
		annotations.CheckDomain:        strings.Repeat("a", 63) + "." + strings.Repeat("b", 62) + ".c",
		annotations.CheckStatusCodes:   strings.Repeat("200,", 19) + "200",
	})
}

func TestAnnotationsAtTheAPIsLimitsAreAccepted(t *testing.T) {
	t.Parallel()

	limits := atTheLimits()
	settings := parse(t, service(limits), defaults())

	assert.Equal(t, 24*time.Hour, settings.HTTP.CookieLifetime)
	assert.Len(t, settings.HTTP.CookieName, 100)
	assert.Len(t, settings.HealthCheck.Path, 256)
	assert.Len(t, settings.HealthCheck.Domain, 128)
	assert.Len(t, settings.HealthCheck.StatusCodes, 20)

	limits[annotations.HTTPCookieLifetime] = "30"
	assert.Equal(t, 30*time.Second, parse(t, service(limits), defaults()).HTTP.CookieLifetime)
}

func TestAnnotationsBeyondTheAPIsLimitsAreRefusedNamingTheKey(t *testing.T) {
	t.Parallel()

	beyond := map[string]string{
		annotations.HTTPCookieLifetime: "86401",
		annotations.HTTPCookieName:     strings.Repeat("r", 101),
		annotations.CheckPath:          "/" + strings.Repeat("p", 256),
		annotations.CheckDomain:        strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + ".c",
		annotations.CheckStatusCodes:   strings.Repeat("200,", 20) + "200",
	}

	for key, value := range beyond {
		assertRejectedWith(t, atTheLimits(), key, atTheLimits()[key], value)
	}

	assertRejectedWith(t, atTheLimits(), annotations.HTTPCookieLifetime, "30", "29")

	// They are refused together with the other invalid settings.
	_, err := annotations.Parse(service(merged(atTheLimits(), beyond, map[string]string{annotations.Retries: "many"})), defaults())
	require.Error(t, err)

	for _, key := range append(slices.Collect(maps.Keys(beyond)), annotations.Retries) {
		assert.Contains(t, err.Error(), key)
	}
}

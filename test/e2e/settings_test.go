//go:build e2e

package e2e_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

const syncFailed = "SyncLoadBalancerFailed"

// https is the listener of a balancer service that terminates TLS with
// the certificates of the given IDs.
func https(c *assert.CollectT, b schema.LoadBalancer, certificates ...int64) {
	require.Len(c, b.Services, 1)
	assert.Equal(c, "https", b.Services[0].Protocol)
	require.NotNil(c, b.Services[0].HTTP)
	assert.Equal(c, certificates, b.Services[0].HTTP.Certificates)
}

func TestHTTPSServiceTerminatesTLSWithAnUploadedCertificate(t *testing.T) {
	controller(t)

	ns := namespace(t)
	certificate := fake.seed(t, "/_fake/certificates", &schema.Certificate{Name: "cert-" + ns})
	svc := service(t, ns, "web", defaultClass, map[string]string{
		"robotlb/lb-protocol":          "https",
		"robotlb/http-certificates":    "cert-" + ns,
		"robotlb/http-cookie-name":     "ROUTE",
		"robotlb/http-sticky-sessions": "true",
	})

	balancer := converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) { https(c, b, certificate) })
	assert.True(t, balancer.Services[0].HTTP.StickySessions)
	assert.Equal(t, "ROUTE", balancer.Services[0].HTTP.CookieName)
	assert.Equal(t, balancer.PublicNet.IPv4.IP, published(t, svc).Status.LoadBalancer.Ingress[0].IP)
}

func TestManagedCertificateIsTakenOnceIssuedAndItsWaitAnnouncedOnce(t *testing.T) {
	controller(t)

	ns := namespace(t)
	domain := ns + ".example.com"
	svc := service(t, ns, "web", defaultClass, map[string]string{
		"robotlb/lb-protocol":                      "https",
		"robotlb/http-managed-certificate-domains": domain,
	})

	var certificate schema.Certificate

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		certificate = fake.certificateOf(t.Context(), c, string(svc.UID))
		require.NotNil(c, certificate.Status)
		assert.Equal(c, "pending", certificate.Status.Issuance)
		assert.Equal(c, []string{domain}, certificate.DomainNames)
	}, waitFor, tick)

	// The balancer serves the port only once the certificate is issued.
	converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) { assert.Empty(c, b.Services) })
	published(t, svc)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		pending := events(t.Context(), c, svc, "LoadBalancerCertificatePending")
		require.Len(c, pending, 1)
		assert.Equal(c, corev1.EventTypeNormal, pending[0].Type)
		assert.Contains(c, pending[0].Message, domain)
	}, waitFor, tick)

	fake.issue(t, certificate.ID, "completed")
	converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) { https(c, b, certificate.ID) })

	// A repeat of the same note is counted on the same event.
	pending := events(t.Context(), t, svc, "LoadBalancerCertificatePending")
	require.Len(t, pending, 1)
	assert.Equal(t, int32(1), pending[0].Count, "the wait was announced more than once")
}

func TestNewBalancerTakesItsPrimaryIP(t *testing.T) {
	controller(t)

	ns := namespace(t)
	address := "198.51.100.250"
	fake.seed(t, "/_fake/primary_ips", &schema.PrimaryIP{Name: "edge-" + ns, IP: address, Location: schema.Location{Name: "hel1"}})
	svc := service(t, ns, "web", defaultClass, map[string]string{"robotlb/lb-primary-ipv4": "edge-" + ns})

	balancer := converged(t, svc, func(c *assert.CollectT, b schema.LoadBalancer) {
		assert.Equal(c, address, b.PublicNet.IPv4.IP)
	})
	assert.Equal(t, balancer.PublicNet.IPv4.IP, published(t, svc).Status.LoadBalancer.Ingress[0].IP)
}

func TestPausedServiceIsUntouched(t *testing.T) {
	controller(t)

	ns := namespace(t)

	fake.clearJournal(t)

	paused := service(t, ns, "paused", defaultClass, map[string]string{"robotlb/paused": "true"})
	web := published(t, service(t, ns, "web", defaultClass, nil))

	journal := fake.journal(t)
	served(t, journal, web)
	untouched(t, journal, paused)
}

func TestServiceWithSourceRangesIsRefusedAndAServedOneKeepsItsBalancer(t *testing.T) {
	controller(t)

	ns := namespace(t)
	ranges := func(svc *corev1.Service) { svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"} }

	fake.clearJournal(t)

	refused := service(t, ns, "refused", defaultClass, nil, ranges)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		failed := events(t.Context(), c, refused, syncFailed)
		require.NotEmpty(c, failed)
		assert.Equal(c, corev1.EventTypeWarning, failed[0].Type)
		assert.Contains(c, failed[0].Message, "spec.loadBalancerSourceRanges")
	}, waitFor, tick)

	assert.Empty(t, fake.owned(t.Context(), t, string(refused.UID)))
	assert.False(t, slices.ContainsFunc(creates(fake.journal(t)), func(r fakehcloud.Request) bool {
		return strings.Contains(r.Body, string(refused.UID))
	}), "a balancer was created for a service with source ranges")
	assert.Empty(t, get(t.Context(), t, refused).Status.LoadBalancer.Ingress)

	web := service(t, ns, "web", defaultClass, nil)
	balancer := converged(t, web, func(*assert.CollectT, schema.LoadBalancer) {})
	published(t, web)

	changed := get(t.Context(), t, web)
	ranges(changed)
	_, err := kube.CoreV1().Services(ns).Update(t.Context(), changed, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		failed := events(t.Context(), c, web, syncFailed)
		require.NotEmpty(c, failed)
		assert.Contains(c, failed[0].Message, "ignores the ranges")
	}, waitFor, tick)

	kept := fake.owned(t.Context(), t, string(web.UID))
	require.Len(t, kept, 1)
	assert.Equal(t, balancer.ID, kept[0].ID)
	assert.NotEmpty(t, get(t.Context(), t, web).Status.LoadBalancer.Ingress)
}

func TestMetricsServeTheServiceGaugesAndTheRateLimit(t *testing.T) {
	controller(t)

	ns := namespace(t)
	published(t, service(t, ns, "web", defaultClass, nil))

	pods, err := kube.CoreV1().Pods(releaseNamespace).List(t.Context(), metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=" + release})
	require.NoError(t, err)
	require.Len(t, pods.Items, 1)

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		body, err := kube.CoreV1().Pods(releaseNamespace).ProxyGet("http", pods.Items[0].Name, "8080", "/metrics", nil).DoRaw(t.Context())
		require.NoError(c, err)

		served := map[string]string{}
		for line := range strings.Lines(string(body)) {
			if name, value, found := strings.Cut(strings.TrimSpace(line), " "); found && !strings.HasPrefix(name, "#") {
				served[name] = value
			}
		}

		assert.Equal(c, "1", served["robotlb_balancers_managed"])
		assert.Equal(c, "0", served["robotlb_hetzner_ratelimit_gate_closed"])
		assert.Contains(c, served, "robotlb_hetzner_ratelimit_pause_seconds")
	}, waitFor, tick)
}

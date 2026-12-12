package controller_test

import (
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// Event reasons the controller raises for what a balancer could not do.
const (
	reasonPrimaryIPsNotApplied = "LoadBalancerPrimaryIPsNotApplied"
	reasonCertificateFailed    = "LoadBalancerCertificateFailed"
	reasonSettingIgnored       = "LoadBalancerSettingIgnored"
)

func TestManagedDomainsPrimaryIPsAndReverseDNSReachTheBalancer(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(
		annotations.ListenerProtocol, "https",
		annotations.HTTPManagedCertificateDomains, "shop.example.com",
		annotations.PrimaryIPv4, "edge-v4",
		annotations.PrimaryIPv6, "4711",
		annotations.IPv4RDNS, "shop.example.com",
		annotations.IPv6RDNS, "v6.shop.example.com",
	)))))

	spec := requireSpec(t, h, "web")
	assert.Equal(t, []string{"shop.example.com"}, spec.ManagedCertificateDomains)
	assert.Equal(t, "edge-v4", spec.PrimaryIPv4)
	assert.Equal(t, "4711", spec.PrimaryIPv6)
	assert.Equal(t, "shop.example.com", spec.IPv4RDNS)
	assert.Equal(t, "v6.shop.example.com", spec.IPv6RDNS)
	require.Len(t, spec.Services, 1)
	assert.Equal(t, hetzner.ServiceHTTPS, spec.Services[0].Protocol)
}

func TestBalancerWithoutALocationLeavesThePlacementToTheHetznerLayer(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	spec := requireSpec(t, h, "web")
	assert.Empty(t, spec.Location)
	assert.Empty(t, spec.NetworkZone, "the controller picked a network zone itself")

	h = reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs("--default-lb-location=fsn1"))
	assert.Equal(t, "fsn1", requireSpec(t, h, "web").Location, "a configured default location no longer applies")
}

func TestPrimaryIPsTheBalancerDoesNotHaveRaiseAWarningNamingThem(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))

	_, err := h.run(t, "web")
	require.NoError(t, err)
	requireEvents(t, h, reasonPrimaryIPsNotApplied, 0)

	// Asking an existing balancer for a Primary IP is reconciled at once,
	// within the resync, and warned about on that reconcile.
	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.PrimaryIPv4: "edge-v4"}
	require.NoError(t, h.client.Update(t.Context(), svc))
	h.balancers.result.PrimaryIPsNotApplied = []string{"edge-v4"}

	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), 2, "the memo held the Primary IP back until the resync")

	e := requireEvents(t, h, reasonPrimaryIPsNotApplied, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Contains(t, e.Note, "edge-v4")
}

func TestPendingCertificateIsRetriedOnTheMissingTargetsCadenceWithoutTheMemo(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.CertificatePending = true

	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}, requeues(t, h, 3))
	require.Len(t, h.balancers.Calls(), 3, "the memo skipped a reconcile while the certificate was pending")

	// An event within the wait is not skipped either: nothing is memoised.
	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), 4, "the memo skipped a reconcile within the wait")
	requireEvents(t, h, reasonCertificateFailed, 0)

	// Targets that recover while the certificate waits raise no event.
	refuse(h, 2)
	requeues(t, h, 1)
	refuse(h, 0)
	requeues(t, h, 1)
	requireEvents(t, h, controller.ReasonTargetsMissing, 1)

	h.balancers.result.CertificatePending = false
	requeues(t, h, 1)

	h.balancers.result.CertificatePending = true
	assert.Equal(t, []time.Duration{30 * time.Second}, requeues(t, h, 1), "an issued certificate did not start the wait over")
}

// The clock moves past the resync interval while the retried issuance is
// pending, so only the pending result keeps the Warning back.
func TestFailedCertificateIsNotWarnedAgainWhileItsRetriedIssuanceIsPending(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.CertificatePending, h.balancers.result.CertificateFailed = true, "dns_zone_not_found"
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 1)

	h.balancers.result.CertificateFailed = ""
	h.now = h.now.Add(time.Hour)
	_, err := h.run(t, "web")
	require.NoError(t, err)
	requireEvents(t, h, reasonCertificateFailed, 1)

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	_, err = h.run(t, "web")
	require.NoError(t, err)
	requireEvents(t, h, reasonCertificateFailed, 2)
}

func TestFailedCertificateWarnsOnFirstFailureAndWhenTheReasonChanges(t *testing.T) {
	t.Parallel()

	// Every retry here falls within the resync interval, which repeats a
	// warning on its own.
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs("--resync-interval=3600"))
	h.balancers.result.CertificatePending = true
	h.balancers.result.CertificateFailed = "DNS validation failed"

	waits := requeues(t, h, 2)
	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute}, waits)
	require.Len(t, h.balancers.Calls(), 2, "the memo skipped a reconcile while the certificate failed")

	e := requireEvents(t, h, reasonCertificateFailed, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Contains(t, e.Note, "DNS validation failed")

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	assert.Contains(t, requireEvents(t, h, reasonCertificateFailed, 2)[1].Note, "dns_zone_not_found")

	// A retry that leaves the certificate pending without a failure is no
	// new failure, and neither is the same failure after it.
	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 2)

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 2)
}

func TestClientIPSessionAffinityRaisesAWarning(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", func(svc *corev1.Service) {
		svc.Spec.SessionAffinity = corev1.ServiceAffinityClientIP
	}))))

	_, err := h.run(t, "web")
	require.NoError(t, err)

	e := requireEvents(t, h, reasonSettingIgnored, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Contains(t, e.Note, "sessionAffinity")
}

func TestServedServiceThatGainsSourceRangesKeepsItsBalancerAndIsToldSo(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withFinalizers(controller.Finalizer), withIngress("198.51.100.7"),
		func(svc *corev1.Service) { svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"} }))))

	e := requireFailed(t, h, "web", "spec.loadBalancerSourceRanges", "ignores the ranges", "no longer updated")
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Empty(t, h.balancers.Calls(), "the balancer was touched")
	assert.Contains(t, h.service(t, "web").Finalizers, controller.Finalizer)

	for name, svc := range map[string]*corev1.Service{
		"a new service with ranges": lbService("web", func(svc *corev1.Service) { svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"} }),
		"a served service with another invalid setting": lbService("web", withFinalizers(controller.Finalizer), withIngress("198.51.100.7"),
			withAnnotations(annotations.Retries, "many")),
	} {
		h := reconciledHarness(t, objects(threeNodes(), objs(svc)))
		note := requireFailed(t, h, "web").Note
		assert.NotContains(t, note, "ignores the ranges", name)

		if name == "a new service with ranges" {
			assert.Contains(t, note, "spec.loadBalancerSourceRanges", name)
		} else {
			assert.Contains(t, note, annotations.Retries, name)
		}
	}
}

func TestInvalidSettingsFailNamingTheServiceSettings(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", withAnnotations(annotations.Retries, "many")))))
	requireFailed(t, h, "web", "failed to read the service settings")
}

func TestFailedReconcileStillPublishesTheBalancerItReached(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.err = errors.New("failed to add a service: boom")

	requireFailed(t, h, "web", "boom")

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1, "the status lacks the balancer the failed reconcile reached")
	assert.Equal(t, balancer.IPv4, ingress[0].IP)
}

func TestFailedReconcileWithoutABalancerWritesNoStatus(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", withIngress("198.51.100.7")))))
	h.balancers.err = errors.New("failed to look up the network: boom")

	requireFailed(t, h, "web", "boom")
	assert.NotContains(t, h.writes, "status")
	assert.NotEmpty(t, h.service(t, "web").Status.LoadBalancer.Ingress, "the published address was cleared")
}

func TestPort80ReachesTheSpecAsPlainHTTPNextToTheRedirectingListener(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web",
		withAnnotations(annotations.ListenerProtocol, "https", annotations.HTTPCertificates, "web-cert", annotations.HTTPRedirectHTTP, "true"),
		func(svc *corev1.Service) {
			svc.Spec.Ports = append(svc.Spec.Ports, corev1.ServicePort{Name: "https", Port: 443, NodePort: 30443, Protocol: corev1.ProtocolTCP})
		}))))

	spec := requireSpec(t, h, "web")
	require.Len(t, spec.Services, 2)
	assert.Equal(t, 80, spec.Services[0].ListenPort)
	assert.Equal(t, hetzner.ServiceHTTP, spec.Services[0].Protocol)
	assert.Equal(t, 443, spec.Services[1].ListenPort)
	require.NotNil(t, spec.Services[1].HTTP)
	assert.True(t, spec.Services[1].HTTP.RedirectHTTP)
}

func TestRevertAfterAReconcileThatLeftTheCertificatePendingIsApplied(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	setAlgorithm := func(algorithm string) {
		svc := h.service(t, "web")
		svc.Annotations = map[string]string{annotations.Algorithm: algorithm}
		require.NoError(t, h.client.Update(t.Context(), svc))
	}

	setAlgorithm("round-robin")
	_, err := h.run(t, "web")
	require.NoError(t, err)

	setAlgorithm("least-connections")
	h.balancers.result.CertificatePending = true
	_, err = h.run(t, "web")
	require.NoError(t, err)

	setAlgorithm("round-robin")
	h.balancers.result.CertificatePending = false
	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), 3, "the memo skipped the revert to what an earlier reconcile applied")
}

func TestFailedReconcileThatYieldsNoAddressKeepsThePublishedOne(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", withIngress("10.0.0.2"),
		withAnnotations(annotations.PublicInterface, "false", annotations.Network, "net-b")))))
	h.balancers.result = hetzner.Result{Balancer: hetzner.Balancer{ID: 7, Name: "web.shop"}}
	h.balancers.err = errors.New("failed to attach the load balancer to network net-b: boom")

	requireFailed(t, h, "web", "boom")
	assert.NotContains(t, h.writes, "status")

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1, "the published address was cleared")
	assert.Equal(t, "10.0.0.2", ingress[0].IP)
}

func TestNewServiceWithSourceRangesIsNeverToldOfABalancerItDoesNotHave(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", func(svc *corev1.Service) {
		svc.Spec.LoadBalancerSourceRanges = []string{"192.0.2.0/24"}
	}))))

	for range 2 {
		_, err := h.run(t, "web")
		require.Error(t, err)
	}

	for _, e := range requireEvents(t, h, controller.ReasonSyncFailed, 2) {
		assert.Contains(t, e.Note, "spec.loadBalancerSourceRanges")
		assert.NotContains(t, e.Note, "ignores the ranges")
	}
}

func TestCertificateAndRefusedTargetsBackOffEachOnItsOwn(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	refuse(h, 1)
	requeues(t, h, 6)

	// A certificate that starts waiting while targets have long been
	// refused is retried after 30 seconds all the same.
	h.balancers.result.CertificatePending = true
	assert.Equal(t, []time.Duration{30 * time.Second}, requeues(t, h, 1))

	// Its failure is forgotten once it is issued, even while targets stay
	// refused, so the next failure is a first one again.
	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 1)

	h.balancers.result.CertificatePending, h.balancers.result.CertificateFailed = false, ""
	requeues(t, h, 1)

	h.balancers.result.CertificatePending, h.balancers.result.CertificateFailed = true, "dns_zone_not_found"
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 2)
}

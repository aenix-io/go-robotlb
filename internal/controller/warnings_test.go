package controller_test

import (
	"context"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// Event reasons the controller raises about managed certificates.
const (
	reasonCertificatePending = "LoadBalancerCertificatePending"
	reasonCertificateInUse   = "LoadBalancerCertificateInUse"
)

// lasting is a condition the controller warns about while it lasts.
type lasting struct {
	reason string
	// hold makes every following reconcile of web report the condition,
	// or no longer report it.
	hold func(t *testing.T, h *harness, on bool)
}

func lastingConditions() map[string]lasting {
	result := func(set func(*hetzner.Result, bool)) func(*testing.T, *harness, bool) {
		return func(_ *testing.T, h *harness, on bool) { set(&h.balancers.result, on) }
	}

	return map[string]lasting{
		"refused targets": {controller.ReasonTargetsMissing, result(func(r *hetzner.Result, on bool) {
			r.TargetsRefused = map[bool]int{true: 2}[on]
		})},
		"targets left out": {controller.ReasonTargetsDropped, result(func(r *hetzner.Result, on bool) {
			r.TargetsDropped = map[bool]int{true: 2}[on]
		})},
		"failed certificate": {reasonCertificateFailed, result(func(r *hetzner.Result, on bool) {
			r.CertificatePending, r.CertificateFailed = on, map[bool]string{true: "dns_zone_not_found"}[on]
		})},
		"Primary IPs not applied": {reasonPrimaryIPsNotApplied, result(func(r *hetzner.Result, on bool) {
			r.PrimaryIPsNotApplied = map[bool][]string{true: {"edge-v4"}}[on]
		})},
		"certificates in use": {reasonCertificateInUse, result(func(r *hetzner.Result, on bool) {
			r.CertificatesInUse = map[bool][]hetzner.CertificateInUse{true: {{Name: "web.shop-old", UsedBy: []string{"load_balancer 42"}}}}[on]
		})},
		"ignored setting": {reasonSettingIgnored, func(t *testing.T, h *harness, on bool) {
			t.Helper()

			svc := h.service(t, "web")
			svc.Spec.SessionAffinity = map[bool]corev1.ServiceAffinity{true: corev1.ServiceAffinityClientIP, false: corev1.ServiceAffinityNone}[on]
			require.NoError(t, h.client.Update(t.Context(), svc))
		}},
	}
}

// touch changes a setting of web that the memo fingerprints, as a watch
// event would, so the next reconcile is not skipped.
func touch(t *testing.T, h *harness) {
	t.Helper()

	svc := h.service(t, "web")
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}

	if svc.Annotations[annotations.Algorithm] == "round-robin" {
		svc.Annotations[annotations.Algorithm] = "least-connections"
	} else {
		svc.Annotations[annotations.Algorithm] = "round-robin"
	}

	require.NoError(t, h.client.Update(t.Context(), svc))
}

func countEvents(h *harness, reason string) int {
	count := 0

	for _, e := range h.recorder.Events() {
		if e.Reason == reason {
			count++
		}
	}

	return count
}

func TestCompletedReleaseLetsALastingWarningBeRaisedAgainWithinItsInterval(t *testing.T) {
	t.Parallel()

	for name, c := range lastingConditions() {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
		c.hold(t, h, true)

		_, err := h.run(t, "web")
		require.NoError(t, err, name)
		require.Equal(t, 1, countEvents(h, c.reason), name)

		svc := h.service(t, "web")
		svc.Spec.LoadBalancerClass = new("example.com/other")
		require.NoError(t, h.client.Update(t.Context(), svc))

		_, err = h.run(t, "web")
		require.NoError(t, err, name)
		require.Contains(t, h.balancers.Calls(), "release", name)

		svc = h.service(t, "web")
		svc.Spec.LoadBalancerClass = new(ownClass)
		require.NoError(t, h.client.Update(t.Context(), svc))

		_, err = h.run(t, "web")
		require.NoError(t, err, name)
		assert.Equal(t, 2, countEvents(h, c.reason), "%s: the released service kept its Warning", name)
	}
}

func TestWarningsRepeatOncePerResyncWhileTheConditionLasts(t *testing.T) {
	t.Parallel()

	for name, c := range lastingConditions() {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
		start := h.now
		reconcileAt := func(at time.Duration, want int) {
			t.Helper()

			h.now = start.Add(at)
			touch(t, h)

			_, err := h.run(t, "web")
			require.NoError(t, err, name)
			assert.Equal(t, want, countEvents(h, c.reason), "%s: warnings after the reconcile at %s", name, at)
		}

		c.hold(t, h, true)
		reconcileAt(0, 1)
		reconcileAt(10*time.Second, 1)
		reconcileAt(5*time.Minute, 2)
		reconcileAt(5*time.Minute+10*time.Second, 2)
		reconcileAt(10*time.Minute, 3)

		c.hold(t, h, false)
		reconcileAt(10*time.Minute+10*time.Second, 3)

		c.hold(t, h, true)
		reconcileAt(10*time.Minute+20*time.Second, 4)
	}
}

func TestWarningsAreNotRaisedOnBackoffStepsOrWatchEvents(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	start := h.now
	conditions := lastingConditions()

	for _, c := range conditions {
		c.hold(t, h, true)
	}

	assert.Equal(t, []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute}, requeues(t, h, 3))

	h.now = h.now.Add(10 * time.Second)
	touch(t, h)

	_, err := h.run(t, "web")
	require.NoError(t, err)

	for name, c := range conditions {
		assert.Equal(t, 1, countEvents(h, c.reason), "%s: a backoff step or a watch event warned again", name)
	}

	h.now = start.Add(5 * time.Minute)
	requeues(t, h, 1)

	for name, c := range conditions {
		assert.Equal(t, 2, countEvents(h, c.reason), "%s: no warning once the resync interval passed", name)
	}
}

// managedDomains makes svc an https service with the managed certificate
// for domains.
func managedDomains(domains string) func(*corev1.Service) {
	return withAnnotations(annotations.ListenerProtocol, "https", annotations.HTTPManagedCertificateDomains, domains)
}

func setManagedDomains(t *testing.T, h *harness, domains string) {
	t.Helper()

	svc := h.service(t, "web")
	svc.Annotations[annotations.HTTPManagedCertificateDomains] = domains
	require.NoError(t, h.client.Update(t.Context(), svc))
}

func TestCertificateFailureForOtherDomainsWarnsAgain(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.balancers.result.CertificatePending, h.balancers.result.CertificateFailed = true, "dns_zone_not_found"

	requeues(t, h, 1)
	assert.Contains(t, requireEvents(t, h, reasonCertificateFailed, 1)[0].Note, "a.example.com")

	setManagedDomains(t, h, "b.example.com")
	requeues(t, h, 1)
	assert.Contains(t, requireEvents(t, h, reasonCertificateFailed, 2)[1].Note, "b.example.com")

	// A certificate that failed from the start is never announced as
	// pending, not even while its issuance is retried.
	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 0)
}

func TestPendingCertificateRaisesOneNormalEventPerDomains(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.balancers.result.CertificatePending = true

	requeues(t, h, 3)

	e := requireEvents(t, h, reasonCertificatePending, 1)[0]
	assert.Equal(t, corev1.EventTypeNormal, e.Type)
	assert.Contains(t, e.Note, "a.example.com")

	// A failure, and the retries of the issuance after it, announce
	// nothing new: the Warning says it failed.
	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 2)
	requireEvents(t, h, reasonCertificatePending, 1)

	setManagedDomains(t, h, "b.example.com")
	requeues(t, h, 2)
	assert.Contains(t, requireEvents(t, h, reasonCertificatePending, 2)[1].Note, "b.example.com")

	h.balancers.result.CertificatePending = false
	requeues(t, h, 1)

	h.balancers.result.CertificatePending = true
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 3)
}

func TestFailedReconcilesNeitherAnnounceAPendingCertificateNorLetItBeAnnouncedTwice(t *testing.T) {
	t.Parallel()

	for _, step := range failedSteps {
		h, arm := failingHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
		h.balancers.result.CertificatePending = true

		fail := func() {
			t.Helper()

			disarm := arm(step)
			_, err := h.run(t, "web")
			require.Error(t, err, step)
			disarm()
		}

		fail()
		assert.Zero(t, countEvents(h, reasonCertificatePending), step)

		requeues(t, h, 1)
		assert.Equal(t, 1, countEvents(h, reasonCertificatePending), step)

		fail()
		requeues(t, h, 1)
		assert.Equal(t, 1, countEvents(h, reasonCertificatePending), step)
	}
}

func TestPendingCertificateIsAnnouncedAgainOnceItsDomainsChangedBack(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.balancers.result.CertificatePending = true
	h.balancers.result.CertificateFailed = `creating certificate "web.shop-0a1b2c3d" was refused: rate_limit_exceeded`
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 0)

	h.balancers.result.CertificateFailed = ""
	setManagedDomains(t, h, "b.example.com")
	requeues(t, h, 1)
	assert.Contains(t, requireEvents(t, h, reasonCertificatePending, 1)[0].Note, "b.example.com")

	setManagedDomains(t, h, "a.example.com")
	requeues(t, h, 1)
	assert.Contains(t, requireEvents(t, h, reasonCertificatePending, 2)[1].Note, "a.example.com")
}

func TestCertificatesInUseRaiseAWarningNamingThemAndTheirUsers(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(
		lbService("web"),
		lbService("gone", deleting, withFinalizers(otherFin, controller.Finalizer)),
	)))
	h.balancers.result.CertificatesInUse = []hetzner.CertificateInUse{
		{Name: "web.shop-old", UsedBy: []string{"load_balancer 42", "load_balancer 43"}},
		{Name: "web.shop-older"},
	}

	_, err := h.run(t, "web")
	require.NoError(t, err)

	e := requireEvents(t, h, reasonCertificateInUse, 1)[0]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Equal(t, "shop/web", e.Regarding)

	assert.Equal(t, "managed certificates kept while something else uses them: web.shop-old (used by load_balancer 42, load_balancer 43), web.shop-older", e.Note)

	// A release that leaves a certificate in use still completes.
	h.balancers.releaseResult.CertificatesInUse = []hetzner.CertificateInUse{{Name: "gone.shop-cert", UsedBy: []string{"load_balancer 44"}}}

	_, err = h.run(t, "gone")
	require.NoError(t, err)
	assert.Equal(t, []string{otherFin}, h.service(t, "gone").Finalizers)

	e = requireEvents(t, h, reasonCertificateInUse, 2)[1]
	assert.Equal(t, corev1.EventTypeWarning, e.Type)
	assert.Equal(t, "shop/gone", e.Regarding)
	assert.Equal(t, "managed certificates left in the project because something else uses them: gone.shop-cert (used by load_balancer 44); delete them by hand if no one needs them", e.Note)
}

func TestCertificatesInUseOfARetriedReleaseWarnOnce(t *testing.T) {
	t.Parallel()

	failOnce := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("gone", deleting, withFinalizers(otherFin, controller.Finalizer)))),
		withInterceptor(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if failOnce {
					failOnce = false

					return errors.New("patch refused")
				}

				return c.Patch(ctx, obj, patch, opts...)
			},
		}))
	h.balancers.releaseResult.CertificatesInUse = []hetzner.CertificateInUse{{Name: "gone.shop-cert", UsedBy: []string{"load_balancer 44"}}}

	_, err := h.run(t, "gone")
	require.Error(t, err, "the finalizer patch did not fail")
	requireEvents(t, h, reasonCertificateInUse, 1)

	_, err = h.run(t, "gone")
	require.NoError(t, err)
	assert.Equal(t, []string{otherFin}, h.service(t, "gone").Finalizers)
	requireEvents(t, h, reasonCertificateInUse, 1)
}

func TestReleaseThatFailsAtHetznerRaisesNoCertificateInUseWarning(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("gone", deleting, withFinalizers(otherFin, controller.Finalizer)))))
	h.balancers.releaseResult.CertificatesInUse = []hetzner.CertificateInUse{{Name: "gone.shop-cert", UsedBy: []string{"load_balancer 44"}}}
	h.balancers.releaseErr = errors.New("failed to delete a managed certificate: boom")

	_, err := h.run(t, "gone")
	require.ErrorContains(t, err, "boom")
	require.Contains(t, h.balancers.Calls(), "release")
	assert.Zero(t, countEvents(h, reasonCertificateInUse))
}

func TestManagedDomainsInAnotherOrderAreTheSameCertificate(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com, b.example.com")))))
	h.balancers.result.CertificatePending = true

	requeues(t, h, 1)
	setManagedDomains(t, h, "b.example.com, a.example.com")
	requeues(t, h, 1)
	setManagedDomains(t, h, "b.example.com, a.example.com, b.example.com")
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 1)

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	setManagedDomains(t, h, "a.example.com, b.example.com")
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificateFailed, 1)
}

func TestFailedStatusWriteOnAFailedReconcileIsNamedInTheEvent(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withInterceptor(interceptor.Funcs{
		SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
			return errors.New("status patch refused")
		},
	}))
	h.balancers.err = errors.New("failed to add a service: boom")

	requireFailed(t, h, "web", "boom", "status patch refused")
}

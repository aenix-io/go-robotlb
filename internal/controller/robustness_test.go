package controller_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
)

func TestReconcileAndReleaseRunUnderAFiveMinuteDeadline(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(
		lbService("web"),
		lbService("gone", deleting, withFinalizers(controller.Finalizer)),
	)))

	for _, name := range []string{"web", "gone"} {
		_, err := h.run(t, name)
		require.NoError(t, err, name)
	}

	require.Len(t, h.balancers.deadlines, 2)

	for i, left := range h.balancers.deadlines {
		assert.Greater(t, left, 4*time.Minute+50*time.Second, "call %d has no five minute deadline: %s", i, left)
		assert.LessOrEqual(t, left, 5*time.Minute, "call %d", i)
	}
}

func TestReconcileThatRunsOutOfTimeStillPublishesTheBalancerItReached(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withInterceptor(interceptor.Funcs{
		// The API client refuses a request whose context is done.
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			return c.SubResource(sub).Patch(ctx, obj, p, opts...)
		},
	}))
	h.reconcile.HetznerTimeout = 50 * time.Millisecond
	h.balancers.hang = true

	_, err := h.run(t, "web")
	require.Error(t, err)

	ingress := h.service(t, "web").Status.LoadBalancer.Ingress
	require.Len(t, ingress, 1, "the deadline of the Hetzner calls kept the status from being written")
	assert.Equal(t, balancer.IPv4, ingress[0].IP)
}

func TestTokenOfSixteenCharactersOrMoreIsRedactedWhereverItOccurs(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		token, text, want string
	}{
		"a real token":  {token, `Bearer%20` + token + ` "\n` + token + `" ` + token + `x`, `Bearer%20[redacted] "\n[redacted]" [redacted]x`},
		"16 characters": {"abcdefghijklmnop", "xabcdefghijklmnop0", "x[redacted]0"},
	} {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withArgs("--hcloud-token="+c.token))
		h.balancers.err = errors.New(c.text)

		_, err := h.run(t, "web")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), c.want, name)
		assert.Contains(t, requireEvents(t, h, controller.ReasonSyncFailed, 1)[0].Note, c.want, name)
	}
}

func TestTokenInTheNoteOfALastingWarningIsRedacted(t *testing.T) {
	t.Parallel()

	// A Primary IP annotation that carries the token by mistake.
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.balancers.result.PrimaryIPsNotApplied = []string{token}

	_, err := h.run(t, "web")
	require.NoError(t, err)

	note := requireEvents(t, h, reasonPrimaryIPsNotApplied, 1)[0].Note
	assert.NotContains(t, note, token)
	assert.Contains(t, note, "[redacted]")

	// The token straddles the cut at MaxEventNote bytes: cutting first
	// would leave its first half, which no longer matches the token.
	h = reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	prefix := "Primary IPs the load balancer does not have: "
	filler := strings.Repeat("x", controller.MaxEventNote-len(prefix)-len(", ")-len(token)/2)
	h.balancers.result.PrimaryIPsNotApplied = []string{filler, token}

	_, err = h.run(t, "web")
	require.NoError(t, err)

	note = requireEvents(t, h, reasonPrimaryIPsNotApplied, 1)[0].Note
	require.True(t, strings.HasPrefix(note, prefix+filler+", "), "the token no longer straddles the cut")
	assert.NotContains(t, note, token[:len(token)/2])
}

func TestWithoutATokenNothingIsRedacted(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	h.reconcile.Config.HCloudToken = ""
	h.balancers.err = errors.New("refused: boom")

	_, err := h.run(t, "web")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refused: boom")
}

func TestReleaseRetriedAfterAFailedFinalizerPatchCountsTheServiceOnce(t *testing.T) {
	t.Parallel()

	failOnce := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"), lbService("api"))), withInterceptor(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetDeletionTimestamp() != nil && failOnce {
				failOnce = false

				return errors.New("patch refused")
			}

			return c.Patch(ctx, obj, patch, opts...)
		},
	}))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	for _, name := range []string{"web", "api"} {
		_, err := h.run(t, name)
		require.NoError(t, err, name)
	}

	require.NoError(t, h.client.Delete(t.Context(), h.service(t, "web")))

	_, err := h.run(t, "web")
	require.Error(t, err, "the finalizer patch did not fail")
	assert.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"], "the service whose balancers the release deleted still counts")

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"])
}

// conflictBackoff reads robotlb_services_conflict_backoff and fails the test
// when the registry does not export it.
func conflictBackoff(t *testing.T, registry *prometheus.Registry) float64 {
	t.Helper()

	values := gauges(t, registry)
	require.Contains(t, values, "robotlb_services_conflict_backoff")

	return values["robotlb_services_conflict_backoff"]
}

func TestSoleStatusConflictsCountInTheGaugeUntilASuccess(t *testing.T) {
	t.Parallel()

	conflict := true
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	for range 2 {
		_, err := h.run(t, "web")
		require.NoError(t, err)
	}

	assert.Equal(t, 1.0, conflictBackoff(t, registry), "a service with repeated conflicts counts once")

	conflict = false
	h.balancers.err = errors.New("hetzner cloud is down")
	_, err := h.run(t, "web")
	require.Error(t, err)
	assert.Equal(t, 1.0, conflictBackoff(t, registry), "an unrelated failure cleared the gauge")

	h.balancers.err = nil
	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Zero(t, conflictBackoff(t, registry), "a successful reconcile left the service counted")
}

func TestPausedServiceKeepsItsStatusConflictCounted(t *testing.T) {
	t.Parallel()

	conflict := false
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	// A running Service with a finalizer and a published address, so the
	// paused reconcile below gets past the checks of the paused gauge.
	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.NotEmpty(t, h.service(t, "web").Status.LoadBalancer.Ingress)

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
	require.NoError(t, h.client.Update(t.Context(), svc))
	h.balancers.result.Balancer.IPv4 = "198.51.100.8"
	conflict = true

	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, 1.0, conflictBackoff(t, registry))

	svc = h.service(t, "web")
	svc.Annotations[annotations.Paused] = "true"
	require.NoError(t, h.client.Update(t.Context(), svc))

	calls := len(h.balancers.Calls())
	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), calls, "the paused service was reconciled")
	assert.Equal(t, 1.0, conflictBackoff(t, registry), "the pause cleared the gauge")
}

// writeConflicts switches the 409 answers of the status writes and the
// finalizer patches on and off.
type writeConflicts struct{ status, finalizer bool }

func withWriteConflicts(conflicts *writeConflicts) harnessOption {
	conflict := func(name string) error {
		return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, name, nil)
	}

	return withInterceptor(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if conflicts.finalizer {
				return conflict(obj.GetName())
			}

			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if conflicts.status {
				return conflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
}

// Only a successful reconcile and forgetting the service clear the conflict
// backoff gauge; every other way out of a reconcile leaves it counted.
func TestCountedServiceStaysCountedOnEveryOtherExit(t *testing.T) {
	t.Parallel()

	pause := func(t *testing.T, h *harness, _ *writeConflicts) {
		t.Helper()

		svc := h.service(t, "web")
		svc.Annotations[annotations.Paused] = "true"
		require.NoError(t, h.client.Update(t.Context(), svc))

		calls := len(h.balancers.Calls())
		_, err := h.run(t, "web")
		require.NoError(t, err)
		require.Len(t, h.balancers.Calls(), calls, "the paused service was reconciled")
	}

	for name, test := range map[string]struct {
		restart bool
		exit    func(t *testing.T, h *harness, conflicts *writeConflicts)
	}{
		"rate-limited reconcile": {exit: func(t *testing.T, h *harness, conflicts *writeConflicts) {
			t.Helper()

			conflicts.status = false
			h.balancers.err = hetzner.NewRateLimitedError(time.Minute)
			result, err := h.run(t, "web")
			require.NoError(t, err)
			require.Positive(t, result.RequeueAfter, "the rate-limit pause was not taken")
		}},
		"unrelated failure": {exit: func(t *testing.T, h *harness, conflicts *writeConflicts) {
			t.Helper()

			conflicts.status = false
			h.balancers.err = errors.New("hetzner cloud is down")
			_, err := h.run(t, "web")
			require.Error(t, err)
		}},
		"conflict on adding the finalizer": {exit: func(t *testing.T, h *harness, conflicts *writeConflicts) {
			t.Helper()

			// The finalizer was removed by hand while the Service is still
			// served; adding it back gets a 409 and takes the quick retry.
			svc := h.service(t, "web")
			svc.Finalizers = nil
			require.NoError(t, h.client.Update(t.Context(), svc))
			conflicts.finalizer = true

			calls := len(h.balancers.Calls())
			result, err := h.run(t, "web")
			require.NoError(t, err)
			require.Equal(t, time.Second, result.RequeueAfter, "adding the finalizer got no conflict")
			require.Len(t, h.balancers.Calls(), calls, "Hetzner was called without the finalizer")
		}},
		"status clear conflict during a release": {exit: func(t *testing.T, h *harness, _ *writeConflicts) {
			t.Helper()

			// The conflict on the status clear continues the wait the
			// reconcile conflict started and never reaches the deletes.
			svc := h.service(t, "web")
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.LoadBalancerClass = nil
			require.NoError(t, h.client.Update(t.Context(), svc))
			h.balancers.addresses = []string{balancer.IPv4}

			result, err := h.run(t, "web")
			require.NoError(t, err)
			require.Equal(t, 2*time.Second, result.RequeueAfter, "the status clear conflict did not continue the wait")
			require.Empty(t, h.balancers.releases, "the release went through")
		}},
		"pause of a known service":                 {exit: pause},
		"pause of a service unknown after restart": {restart: true, exit: pause},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conflicts := &writeConflicts{}
			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withWriteConflicts(conflicts))
			registry := prometheus.NewRegistry()
			h.reconcile.Metrics = controller.NewServiceMetrics(registry)

			_, err := h.run(t, "web")
			require.NoError(t, err)
			require.NotEmpty(t, h.service(t, "web").Status.LoadBalancer.Ingress)

			if test.restart {
				registry = prometheus.NewRegistry()
				h.restart(controller.NewServiceMetrics(registry))
			}

			svc := h.service(t, "web")
			svc.Annotations = map[string]string{annotations.Algorithm: "least-connections"}
			require.NoError(t, h.client.Update(t.Context(), svc))
			h.balancers.result.Balancer.IPv4 = "198.51.100.8"
			conflicts.status = true

			_, err = h.run(t, "web")
			require.NoError(t, err)
			require.Equal(t, 1.0, conflictBackoff(t, registry), "the sole status conflict was not counted")

			test.exit(t, h, conflicts)
			assert.Equal(t, 1.0, conflictBackoff(t, registry), "this exit cleared the gauge")
		})
	}
}

func TestReleaseStatusConflictsBackOff(t *testing.T) {
	t.Parallel()

	conflict := true
	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"), withStatusConflicts(&conflict))
	h.balancers.addresses = ours
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		assert.Equal(t, want, result.RequeueAfter)
	}

	assert.Empty(t, h.balancers.releases, "the release deleted balancers while the status still names them")
	assert.Equal(t, 1.0, conflictBackoff(t, registry))
	requireEvents(t, h, controller.ReasonSyncFailed, 0)
}

func TestReleaseFinalizerConflictsBackOff(t *testing.T) {
	t.Parallel()

	svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer))
	h := newHarness(t, objects(threeNodes(), objs(svc)), withInterceptor(interceptor.Funcs{
		Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, obj.GetName(), nil)
		},
	}))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	for _, want := range []time.Duration{time.Second, 2 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		assert.Equal(t, want, result.RequeueAfter)
		assert.Equal(t, 1.0, conflictBackoff(t, registry), "the finalizer conflict was not counted")
	}

	assert.Equal(t, []string{"release", "release"}, h.balancers.Calls(), "each retry runs the release")
	requireEvents(t, h, controller.ReasonSyncFailed, 0)
	require.Equal(t, 1, h.reconcile.NameCount(), "the released service was not indexed by name")

	// Someone removes the finalizers by hand; the Service goes, and the next
	// reconcile reads NotFound and forgets it by name.
	svc = h.service(t, "web")
	svc.Finalizers = nil
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Zero(t, h.reconcile.HistoryCount(), "the history survived")
	assert.Zero(t, h.reconcile.NameCount(), "the name index survived")
	assert.Zero(t, conflictBackoff(t, registry), "the gauge survived")
}

func TestCompletedReleaseStartsTheConflictBackoffOver(t *testing.T) {
	t.Parallel()

	conflict := true
	svc := lbService("web", withFinalizers(controller.Finalizer), withIngress(balancer.IPv4), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"), withStatusConflicts(&conflict))
	h.balancers.addresses = ours
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	for _, want := range []time.Duration{time.Second, 2 * time.Second} {
		result, err := h.run(t, "web")
		require.NoError(t, err)
		require.Equal(t, want, result.RequeueAfter)
	}

	require.Equal(t, 1.0, conflictBackoff(t, registry))

	conflict = false
	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, []string{string(svc.UID)}, h.balancers.releases, "the release did not complete")
	assert.Zero(t, conflictBackoff(t, registry), "the completed release left the service counted")

	// Served again, the Service starts its conflict wait at one second.
	svc = h.service(t, "web")
	svc.Spec.LoadBalancerClass = new(ownClass)
	require.NoError(t, h.client.Update(t.Context(), svc))
	h.balancers.result = hetzner.Result{Balancer: balancer}
	conflict = true

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, time.Second, result.RequeueAfter, "the wait before the release carried over")
}

func TestOtherWriteConflictsAreNotCounted(t *testing.T) {
	t.Parallel()

	conflict := func(name string) error {
		return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, name, nil)
	}
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"), lbService("api"))), withInterceptor(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if obj.GetName() == "api" {
				return conflict(obj.GetName())
			}

			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if obj.GetName() == "web" {
				return conflict(obj.GetName())
			}

			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	}))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, 1.0, conflictBackoff(t, registry), "the sole status conflict of web was not counted")

	result, err := h.run(t, "api")
	require.NoError(t, err)
	require.Equal(t, time.Second, result.RequeueAfter, "the finalizer patch of api got no conflict")
	assert.Equal(t, 1.0, conflictBackoff(t, registry), "the finalizer conflict of api was counted")
}

func TestStatusConflictInARateLimitedOrJoinedFailureIsNotCounted(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		failure    error
		returnsErr bool
	}{
		"rate limited":   {failure: hetzner.NewRateLimitedError(time.Minute)},
		"joined failure": {failure: errors.New("hetzner cloud is down"), returnsErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conflict := true
			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"), lbService("api"))), withStatusConflicts(&conflict))
			registry := prometheus.NewRegistry()
			h.reconcile.Metrics = controller.NewServiceMetrics(registry)

			_, err := h.run(t, "web")
			require.NoError(t, err)
			require.Equal(t, 1.0, conflictBackoff(t, registry), "the sole conflict of web was not counted")

			h.balancers.err = test.failure
			result, err := h.run(t, "api")
			if test.returnsErr {
				require.Error(t, err, "the joined failure was not returned")
			} else {
				require.NoError(t, err)
				require.Positive(t, result.RequeueAfter, "the rate-limit pause was not taken")
			}

			event := requireEvents(t, h, controller.ReasonSyncFailed, 1)[0]
			require.Contains(t, event.Note, "failed to write the service status", "the status write got no conflict")
			assert.Equal(t, 1.0, conflictBackoff(t, registry), "the conflict of api was counted")
		})
	}
}

func TestReleaseAndNameCleanupClearTheConflictBackoffGauge(t *testing.T) {
	t.Parallel()

	removals := map[string]func(*testing.T, *harness, *corev1.Service){
		"completed release": func(t *testing.T, h *harness, svc *corev1.Service) {
			t.Helper()
			require.NoError(t, h.client.Delete(t.Context(), svc))
		},
		"forgotten by name": func(t *testing.T, h *harness, svc *corev1.Service) {
			t.Helper()
			svc.Finalizers = nil
			require.NoError(t, h.client.Update(t.Context(), svc))
			require.NoError(t, h.client.Delete(t.Context(), svc))
		},
	}

	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conflict := true
			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withStatusConflicts(&conflict))
			registry := prometheus.NewRegistry()
			h.reconcile.Metrics = controller.NewServiceMetrics(registry)

			_, err := h.run(t, "web")
			require.NoError(t, err)
			require.Equal(t, 1.0, conflictBackoff(t, registry))

			remove(t, h, h.service(t, "web"))
			_, err = h.run(t, "web")
			require.NoError(t, err)
			assert.Zero(t, conflictBackoff(t, registry))
		})
	}
}

// gauges reads the service gauges of registry.
func gauges(t *testing.T, registry *prometheus.Registry) map[string]float64 {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	values := map[string]float64{}
	for _, family := range families {
		values[family.GetName()] = family.GetMetric()[0].GetGauge().GetValue()
	}

	return values
}

func TestGetErrorKeepsPerServiceState(t *testing.T) {
	t.Parallel()

	failGet := false
	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))), withInterceptor(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if failGet && key.Name == "web" {
				return errors.New("temporary get failure")
			}

			return c.Get(ctx, key, obj, opts...)
		},
	}))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)
	h.balancers.result.TargetsRefused = 2
	h.balancers.result.TargetsDropped = 3
	_, err := h.run(t, "web")
	require.NoError(t, err)

	svc := h.service(t, "web")
	spec := h.balancers.LastSpec(t)
	fingerprint := memo.Fingerprint(svc, spec.Targets, spec.Services)
	before := gauges(t, registry)
	failGet = true

	_, err = h.run(t, "web")
	require.ErrorContains(t, err, "failed to get the service")
	_, unchanged := h.memo.Unchanged(svc.UID, fingerprint, h.now)
	assert.True(t, unchanged, "the read error dropped the memo record")
	assert.Equal(t, 1, h.reconcile.HistoryCount(), "the read error dropped the history")
	assert.Equal(t, 1, h.reconcile.NameCount(), "the read error dropped the name index")
	assert.Equal(t, before, gauges(t, registry), "the read error changed the gauges")
}

func TestReleaseHistoryIsForgottenByName(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withClass("example.com/other"), withFinalizers(controller.Finalizer))
	h := newHarness(t, objects(threeNodes(), objs(svc)), withInterceptor(interceptor.Funcs{
		Patch: func(_ context.Context, _ client.WithWatch, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
			return errors.New("finalizer patch refused")
		},
	}))
	h.balancers.releaseResult.CertificatesInUse = []hetzner.CertificateInUse{{Name: "gone.shop-cert"}}

	_, err := h.run(t, "web")
	require.ErrorContains(t, err, "finalizer patch refused")
	require.Equal(t, 1, h.reconcile.HistoryCount())
	require.Equal(t, 1, h.reconcile.NameCount())

	svc = h.service(t, "web")
	svc.Finalizers = nil
	require.NoError(t, h.client.Update(t.Context(), svc))
	require.NoError(t, h.client.Delete(t.Context(), svc))

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Zero(t, h.reconcile.HistoryCount(), "the release history survived")
	assert.Zero(t, h.reconcile.NameCount(), "the release name index survived")
}

func TestClusterIPServiceLeavesNoNameIndex(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objs(lbService("web", func(svc *corev1.Service) {
		svc.Spec.Type = corev1.ServiceTypeClusterIP
		svc.Spec.LoadBalancerClass = nil
	})))

	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Zero(t, h.reconcile.NameCount(), "the unserved Service was indexed")
	assert.Empty(t, h.balancers.Calls())
}

func TestServiceWithoutFinalizerForgetsStateByName(t *testing.T) {
	t.Parallel()

	removals := map[string]func(*testing.T, *harness, *corev1.Service){
		"deleted": func(t *testing.T, h *harness, svc *corev1.Service) {
			t.Helper()
			require.NoError(t, h.client.Delete(t.Context(), svc))
		},
		"no longer served": func(t *testing.T, h *harness, svc *corev1.Service) {
			t.Helper()
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.LoadBalancerClass = nil
			require.NoError(t, h.client.Update(t.Context(), svc))
		},
		"deleting with another finalizer": func(t *testing.T, h *harness, svc *corev1.Service) {
			t.Helper()
			svc.Finalizers = []string{otherFin}
			require.NoError(t, h.client.Update(t.Context(), svc))
			require.NoError(t, h.client.Delete(t.Context(), svc))
		},
	}

	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
			registry := prometheus.NewRegistry()
			h.reconcile.Metrics = controller.NewServiceMetrics(registry)
			h.balancers.result.TargetsRefused = 2
			h.balancers.result.TargetsDropped = 3
			_, err := h.run(t, "web")
			require.NoError(t, err)

			svc := h.service(t, "web")
			spec := h.balancers.LastSpec(t)
			fingerprint := memo.Fingerprint(svc, spec.Targets, spec.Services)
			_, unchanged := h.memo.Unchanged(svc.UID, fingerprint, h.now)
			require.True(t, unchanged, "the successful reconcile left no memo record")
			require.Equal(t, 1, h.reconcile.HistoryCount())
			require.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"])

			svc.Finalizers = nil
			require.NoError(t, h.client.Update(t.Context(), svc))
			remove(t, h, svc)

			calls := len(h.balancers.Calls())
			_, err = h.run(t, "web")
			require.NoError(t, err)
			assert.Len(t, h.balancers.Calls(), calls, "the forgotten service made a Hetzner request")
			_, unchanged = h.memo.Unchanged(svc.UID, fingerprint, h.now)
			assert.False(t, unchanged, "the memo record survived")
			assert.Zero(t, h.reconcile.HistoryCount(), "the history survived")
			assert.Zero(t, h.reconcile.NameCount(), "the name index survived")
			assert.Equal(t, map[string]float64{
				"robotlb_balancers_managed":         0,
				"robotlb_services_targets_missing":  0,
				"robotlb_targets_dropped":           0,
				"robotlb_certificates_pending":      0,
				"robotlb_certificates_failed":       0,
				"robotlb_services_conflict_backoff": 0,
			}, gauges(t, registry))
		})
	}
}

func TestRecreatedServiceReplacesStateOfPreviousUID(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)
	h.balancers.result.TargetsRefused = 2
	h.balancers.result.TargetsDropped = 3
	_, err := h.run(t, "web")
	require.NoError(t, err)

	previous := h.service(t, "web")
	spec := h.balancers.LastSpec(t)
	previousFingerprint := memo.Fingerprint(previous, spec.Targets, spec.Services)
	previous.Finalizers = nil
	require.NoError(t, h.client.Update(t.Context(), previous))
	require.NoError(t, h.client.Delete(t.Context(), previous))

	recreated := lbService("web")
	recreated.UID = "uid-recreated"
	recreated.ResourceVersion = ""
	require.NoError(t, h.client.Create(t.Context(), recreated))
	_, err = h.run(t, "web")
	require.NoError(t, err)

	_, unchanged := h.memo.Unchanged(previous.UID, previousFingerprint, h.now)
	assert.False(t, unchanged, "the previous UID kept its memo record")
	current := h.service(t, "web")
	spec = h.balancers.LastSpec(t)
	_, unchanged = h.memo.Unchanged(current.UID, memo.Fingerprint(current, spec.Targets, spec.Services), h.now)
	assert.True(t, unchanged, "the new UID has no memo record")
	assert.Equal(t, 1, h.reconcile.HistoryCount(), "the previous UID kept its history")
	assert.Equal(t, 1, h.reconcile.NameCount(), "the new UID is not indexed by name")
	assert.Equal(t, map[string]float64{
		"robotlb_balancers_managed":         1,
		"robotlb_services_targets_missing":  1,
		"robotlb_targets_dropped":           3,
		"robotlb_certificates_pending":      0,
		"robotlb_certificates_failed":       0,
		"robotlb_services_conflict_backoff": 0,
	}, gauges(t, registry))
}

func TestServiceGaugesFollowTheReconciledServices(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(
		lbService("web"),
		lbService("api"),
		lbService("idle"),
	)))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	h.balancers.result = hetzner.Result{Balancer: balancer, TargetsRefused: 2, TargetsDropped: 3, CertificatePending: true}
	_, err := h.run(t, "web")
	require.NoError(t, err)

	h.balancers.result = hetzner.Result{Balancer: balancer, TargetsDropped: 1, CertificatePending: true, CertificateFailed: "DNS validation failed"}
	_, err = h.run(t, "api")
	require.NoError(t, err)

	h.balancers.result, h.balancers.err = hetzner.Result{}, errors.New("failed to look up the network: boom")
	_, err = h.run(t, "idle")
	require.Error(t, err)

	assert.Equal(t, map[string]float64{
		"robotlb_balancers_managed":         2,
		"robotlb_services_targets_missing":  1,
		"robotlb_targets_dropped":           4,
		"robotlb_certificates_pending":      1,
		"robotlb_certificates_failed":       1,
		"robotlb_services_conflict_backoff": 0,
	}, gauges(t, registry))

	// The same service reconciled again replaces what it counted.
	h.balancers.result, h.balancers.err = hetzner.Result{Balancer: balancer}, nil
	h.now = h.now.Add(time.Hour)
	_, err = h.run(t, "web")
	require.NoError(t, err)

	assert.Equal(t, map[string]float64{
		"robotlb_balancers_managed":         2,
		"robotlb_services_targets_missing":  0,
		"robotlb_targets_dropped":           1,
		"robotlb_certificates_pending":      0,
		"robotlb_certificates_failed":       1,
		"robotlb_services_conflict_backoff": 0,
	}, gauges(t, registry))

	// A reconcile the memo skips leaves the gauges as they were.
	before, calls := gauges(t, registry), len(h.balancers.Calls())
	_, err = h.run(t, "web")
	require.NoError(t, err)
	require.Len(t, h.balancers.Calls(), calls, "the memo did not skip the reconcile")
	assert.Equal(t, before, gauges(t, registry), "the reconcile the memo skipped changed the gauges")

	api := h.service(t, "api")
	require.NoError(t, h.client.Delete(t.Context(), api))

	_, err = h.run(t, "api")
	require.NoError(t, err)

	assert.Equal(t, map[string]float64{
		"robotlb_balancers_managed":         1,
		"robotlb_services_targets_missing":  0,
		"robotlb_targets_dropped":           0,
		"robotlb_certificates_pending":      0,
		"robotlb_certificates_failed":       0,
		"robotlb_services_conflict_backoff": 0,
	}, gauges(t, registry), "a released service still counts")
}

func TestServiceCountsAsFailedFromARefusalUntilItsCertificateIsIssuedOrItsDomainsChange(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	certificates := func() [2]float64 {
		values := gauges(t, registry)

		return [2]float64{values["robotlb_certificates_pending"], values["robotlb_certificates_failed"]}
	}
	pending, failed := [2]float64{1, 0}, [2]float64{0, 1}

	h.balancers.result.CertificatePending = true
	requeues(t, h, 1)
	assert.Equal(t, pending, certificates())

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	assert.Equal(t, failed, certificates())

	// The retry after the refusal is pending: still failed.
	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 2)
	assert.Equal(t, failed, certificates(), "a pending retry after a refusal counts as pending")

	setManagedDomains(t, h, "b.example.com")
	requeues(t, h, 1)
	assert.Equal(t, pending, certificates(), "the refusal for other domains still counts")

	setManagedDomains(t, h, "a.example.com")
	requeues(t, h, 1)
	assert.Equal(t, pending, certificates(), "the refusal before the domains changed and changed back still counts")

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	h.balancers.result.CertificatePending, h.balancers.result.CertificateFailed = false, ""
	requeues(t, h, 1)
	assert.Equal(t, [2]float64{0, 0}, certificates(), "an issued certificate still counts")

	h.balancers.result.CertificatePending = true
	requeues(t, h, 1)
	assert.Equal(t, pending, certificates(), "the refusal before the issue still counts")
}

// failedSteps are the steps at which a reconcile fails after its Hetzner
// calls returned a result, so that it is not successful (M-K1) although it
// has the result in hand.
var failedSteps = []string{"at its Hetzner calls", "at its status write"}

// failedReleaseSteps are the steps at which a release fails, so that it
// does not complete (M-K1).
var failedReleaseSteps = []string{failedSteps[0], "at its finalizer patch"}

// failingHarness is a reconciled harness whose next reconciles and
// releases of web fail at step once fail(step) is called, until the
// returned disarm is.
func failingHarness(t *testing.T, objects []client.Object) (*harness, func(step string) func()) {
	t.Helper()

	var failStatus, failPatch bool

	h := reconciledHarness(t, objects, withInterceptor(interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if failPatch {
				return errors.New("patch refused")
			}

			return c.Patch(ctx, obj, patch, opts...)
		},
		SubResourcePatch: func(ctx context.Context, cl client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			if failStatus {
				return errors.New("status write refused")
			}

			return cl.SubResource(sub).Patch(ctx, obj, p, opts...)
		},
	}))

	addresses := 0

	fail := func(step string) func() {
		switch step {
		case failedSteps[0]:
			h.balancers.err = errors.New("failed to update a service")
			h.balancers.releaseErr = errors.New("failed to delete the load balancer")

			return func() { h.balancers.err, h.balancers.releaseErr = nil, nil }
		case failedReleaseSteps[1]:
			failPatch = true

			return func() { failPatch = false }
		}

		// A new address makes the reconcile write the status.
		addresses++
		h.balancers.result.Balancer.IPv4 = fmt.Sprintf("198.51.100.%d", 10+addresses)
		failStatus = true

		return func() { failStatus = false }
	}

	return h, fail
}

func TestRefusalSeenOnlyByAFailedReconcileLeavesThePendingCertificateAnnouncedOnceAndCountedAsPending(t *testing.T) {
	t.Parallel()

	for _, step := range failedSteps {
		h, fail := failingHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
		registry := prometheus.NewRegistry()
		h.reconcile.Metrics = controller.NewServiceMetrics(registry)

		h.balancers.result.CertificatePending = true
		h.balancers.result.CertificateFailed = `creating certificate "web.shop-0a1b2c3d" was refused: rate_limit_exceeded`
		disarm := fail(step)

		certificates := func() [2]float64 {
			values := gauges(t, registry)

			return [2]float64{values["robotlb_certificates_pending"], values["robotlb_certificates_failed"]}
		}

		_, err := h.run(t, "web")
		require.Error(t, err, step)
		assert.Equal(t, [2]float64{0, 0}, certificates(), "%s: the failed reconcile set the gauges", step)

		disarm()
		h.balancers.result.CertificateFailed = ""
		requeues(t, h, 2)

		assert.Equal(t, 1, countEvents(h, reasonCertificatePending), step)
		assert.Zero(t, countEvents(h, reasonCertificateFailed), step)
		assert.Equal(t, [2]float64{1, 0}, certificates(), step)
	}
}

func TestCompletedReleaseForgetsTheCertificateFailure(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	h.balancers.result.CertificatePending = true
	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)

	svc := h.service(t, "web")
	svc.Spec.LoadBalancerClass = new("example.com/other")
	require.NoError(t, h.client.Update(t.Context(), svc))
	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Contains(t, h.balancers.Calls(), "release")

	h.balancers.result.CertificateFailed = ""
	svc = h.service(t, "web")
	svc.Spec.LoadBalancerClass = new(ownClass)
	require.NoError(t, h.client.Update(t.Context(), svc))
	requeues(t, h, 1)

	values := gauges(t, registry)
	assert.Equal(t, [2]float64{1, 0}, [2]float64{values["robotlb_certificates_pending"], values["robotlb_certificates_failed"]})
	requireEvents(t, h, reasonCertificatePending, 1)
}

func TestRestartLetsALastingWarningBeRaisedAgainWithinItsInterval(t *testing.T) {
	t.Parallel()

	for name, c := range lastingConditions() {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
		c.hold(t, h, true)

		_, err := h.run(t, "web")
		require.NoError(t, err, name)
		require.Equal(t, 1, countEvents(h, c.reason), name)

		h.restart(nil)

		_, err = h.run(t, "web")
		require.NoError(t, err, name)
		assert.Equal(t, 2, countEvents(h, c.reason), "%s: the new reconciler knew the Warning", name)
	}
}

func TestRestartLetsAPendingCertificateBeAnnouncedAgainAlsoAfterAFailure(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.balancers.result.CertificatePending = true
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 1)

	h.restart(nil)
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 2)

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 2)

	h.restart(nil)
	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 1)
	requireEvents(t, h, reasonCertificatePending, 3)
}

func TestRestartCountsAPendingRetryAfterAFailureAsPendingUntilAFailureIsFoundAgain(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
	h.reconcile.Metrics = controller.NewServiceMetrics(prometheus.NewRegistry())
	h.balancers.result.CertificatePending = true
	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)

	registry := prometheus.NewRegistry()
	h.restart(controller.NewServiceMetrics(registry))

	certificates := func() [2]float64 {
		values := gauges(t, registry)

		return [2]float64{values["robotlb_certificates_pending"], values["robotlb_certificates_failed"]}
	}

	h.balancers.result.CertificateFailed = ""
	requeues(t, h, 2)
	assert.Equal(t, [2]float64{1, 0}, certificates(), "the retry after the restart counts as pending")

	h.balancers.result.CertificateFailed = "dns_zone_not_found"
	requeues(t, h, 1)
	assert.Equal(t, [2]float64{0, 1}, certificates(), "a failure found again counts as failed")
}

func TestPausedServiceGaugesAfterRestartFollowPublishedAddress(t *testing.T) {
	t.Parallel()

	services := map[string]struct {
		svc     *corev1.Service
		managed float64
	}{
		"published address": {
			svc:     lbService("web", paused("true"), withFinalizers(controller.Finalizer), withIngress(balancer.IPv4)),
			managed: 1,
		},
		"no published address": {
			svc:     lbService("web", paused("true"), withFinalizers(controller.Finalizer)),
			managed: 0,
		},
		"published address without finalizer": {
			svc:     lbService("web", paused("true"), withIngress(balancer.IPv4)),
			managed: 0,
		},
	}

	for name, test := range services {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := reconciledHarness(t, objects(threeNodes(), objs(test.svc)))
			registry := prometheus.NewRegistry()
			h.restart(controller.NewServiceMetrics(registry))

			_, err := h.run(t, "web")
			require.NoError(t, err)
			assert.Empty(t, h.balancers.Calls())
			assert.Equal(t, map[string]float64{
				"robotlb_balancers_managed":         test.managed,
				"robotlb_services_targets_missing":  0,
				"robotlb_targets_dropped":           0,
				"robotlb_certificates_pending":      0,
				"robotlb_certificates_failed":       0,
				"robotlb_services_conflict_backoff": 0,
			}, gauges(t, registry))

			if test.managed == 0 {
				return
			}

			_, err = h.run(t, "web")
			require.NoError(t, err)
			assert.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"], "the second paused reconcile counted the Service again")

			require.NoError(t, h.client.Delete(t.Context(), h.service(t, "web")))
			_, err = h.run(t, "web")
			require.NoError(t, err)
			assert.Equal(t, map[string]float64{
				"robotlb_balancers_managed":         0,
				"robotlb_services_targets_missing":  0,
				"robotlb_targets_dropped":           0,
				"robotlb_certificates_pending":      0,
				"robotlb_certificates_failed":       0,
				"robotlb_services_conflict_backoff": 0,
			}, gauges(t, registry), "the released paused Service still counts")
		})
	}
}

func TestPausedServiceBeingDeletedOrNoLongerServedDoesNotCountAfterRestart(t *testing.T) {
	t.Parallel()

	for name, svc := range map[string]*corev1.Service{
		"deleted":          lbService("web", paused("true"), deleting, withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4)),
		"of another class": lbService("web", paused("true"), withClass("example.com/other"), withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := reconciledHarness(t, objects(threeNodes(), objs(svc)))
			registry := prometheus.NewRegistry()
			h.restart(controller.NewServiceMetrics(registry))

			// A failed release keeps whatever the reconcile counted.
			h.balancers.releaseErr = errors.New("failed to delete the load balancer")

			_, err := h.run(t, "web")
			require.Error(t, err)
			assert.Equal(t, []string{"release"}, h.balancers.Calls())
			assert.Zero(t, gauges(t, registry)["robotlb_balancers_managed"], "a paused Service that is being released counts as managed")
		})
	}
}

func TestReconcileThatReadsThePauseLeavesTheGaugesAsTheyWere(t *testing.T) {
	t.Parallel()

	h := reconciledHarness(t, objects(threeNodes(), objs(lbService("web"))))
	registry := prometheus.NewRegistry()
	h.reconcile.Metrics = controller.NewServiceMetrics(registry)

	_, err := h.run(t, "web")
	require.NoError(t, err)
	require.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"])

	svc := h.service(t, "web")
	svc.Annotations = map[string]string{annotations.Paused: "true"}
	require.NoError(t, h.client.Update(t.Context(), svc))

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, 1.0, gauges(t, registry)["robotlb_balancers_managed"], "the reconcile that read the pause changed the gauges")
}

func TestPausesFailuresAndFailedReleasesKeepWhatTheControllerRemembers(t *testing.T) {
	t.Parallel()

	setClass := func(t *testing.T, h *harness, class string) {
		t.Helper()

		svc := h.service(t, "web")
		svc.Spec.LoadBalancerClass = new(class)
		require.NoError(t, h.client.Update(t.Context(), svc))
	}

	setPaused := func(t *testing.T, h *harness, paused bool) {
		t.Helper()

		svc := h.service(t, "web")
		if paused {
			svc.Annotations[annotations.Paused] = "true"
		} else {
			delete(svc.Annotations, annotations.Paused)
		}

		require.NoError(t, h.client.Update(t.Context(), svc))
	}

	paths := map[string]func(t *testing.T, h *harness, fail func(string) func()){
		"a reconcile that reads the pause": func(t *testing.T, h *harness, _ func(string) func()) {
			t.Helper()

			setPaused(t, h, true)
			_, err := h.run(t, "web")
			require.NoError(t, err)
			setPaused(t, h, false)
		},
		"a reconcile that fails " + failedSteps[0]: func(t *testing.T, h *harness, fail func(string) func()) {
			t.Helper()

			disarm := fail(failedSteps[0])
			_, err := h.run(t, "web")
			require.Error(t, err)
			disarm()
		},
		"a reconcile that fails " + failedSteps[1]: func(t *testing.T, h *harness, fail func(string) func()) {
			t.Helper()

			disarm := fail(failedSteps[1])
			_, err := h.run(t, "web")
			require.Error(t, err)
			disarm()
		},
	}

	for _, step := range failedReleaseSteps {
		paths["a release that fails "+step] = func(t *testing.T, h *harness, fail func(string) func()) {
			t.Helper()

			setClass(t, h, "example.com/other")
			disarm := fail(step)
			_, err := h.run(t, "web")
			require.Error(t, err)
			require.Contains(t, h.balancers.Calls(), "release")
			disarm()
			setClass(t, h, ownClass)
		}
	}

	// That release got through its Hetzner calls, so the service left the
	// gauges (M-P2).
	leavesTheGauges := "a release that fails " + failedReleaseSteps[1]

	for name, path := range paths {
		h, fail := failingHarness(t, objects(threeNodes(), objs(lbService("web", managedDomains("a.example.com")))))
		registry := prometheus.NewRegistry()
		h.reconcile.Metrics = controller.NewServiceMetrics(registry)

		run := func() {
			t.Helper()

			_, err := h.run(t, "web")
			require.NoError(t, err, name)
		}

		h.balancers.result.CertificatePending = true
		run()
		h.balancers.result.CertificateFailed = "dns_zone_not_found"
		run()
		require.Equal(t, 1, countEvents(h, reasonCertificatePending), name)
		require.Equal(t, 1, countEvents(h, reasonCertificateFailed), name)

		want := gauges(t, registry)
		if name == leavesTheGauges {
			for gauge := range want {
				want[gauge] = 0
			}
		}

		path(t, h, fail)
		assert.Equal(t, want, gauges(t, registry), "%s: the gauges", name)

		h.balancers.result.CertificateFailed = ""
		run()
		assert.Equal(t, 1, countEvents(h, reasonCertificatePending), "%s: the pending certificate was announced again", name)
		assert.Equal(t, 1.0, gauges(t, registry)["robotlb_certificates_failed"], "%s: the failure was forgotten", name)

		h.balancers.result.CertificateFailed = "dns_zone_not_found"
		run()
		assert.Equal(t, 1, countEvents(h, reasonCertificateFailed), "%s: the Warning was raised again within its interval", name)
	}
}

func TestTwoReconcilersShareTheServiceGaugesOfARegistry(t *testing.T) {
	t.Parallel()

	registry := prometheus.NewRegistry()

	for _, name := range []string{"web", "api"} {
		h := reconciledHarness(t, objects(threeNodes(), objs(lbService(name))))
		h.reconcile.Metrics = controller.NewServiceMetrics(registry)

		_, err := h.run(t, name)
		require.NoError(t, err, name)
	}

	assert.Equal(t, 2.0, gauges(t, registry)["robotlb_balancers_managed"])
}

// eventSink keeps the events the broadcaster writes.
type eventSink struct {
	mu     sync.Mutex
	events []corev1.Event
}

func (s *eventSink) Create(event *corev1.Event) (*corev1.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.events = append(s.events, *event)

	return event, nil
}

func (s *eventSink) Update(event *corev1.Event) (*corev1.Event, error) { return event, nil }

// Patch records the event too: client-go patches the event of a repeated
// or combined note instead of creating one.
func (s *eventSink) Patch(event *corev1.Event, _ []byte) (*corev1.Event, error) {
	return s.Create(event)
}

func (s *eventSink) reasons() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	reasons := make([]string, 0, len(s.events))
	for _, event := range s.events {
		reasons = append(reasons, event.Reason)
	}

	return reasons
}

func TestEveryReasonOfAServiceHasItsOwnShareOfTheEventRateLimit(t *testing.T) {
	t.Parallel()

	sink := &eventSink{}
	broadcaster := controller.NewBroadcaster()
	t.Cleanup(broadcaster.Shutdown)
	broadcaster.StartRecordingToSink(sink)

	recorder := broadcaster.NewRecorder(scheme.Scheme, corev1.EventSource{Component: controller.RecorderName})
	svc := lbService("web")

	// Above client-go's default burst, or nothing here is held back.
	const sent = 30

	for refused := range sent {
		recorder.Eventf(svc, corev1.EventTypeWarning, controller.ReasonTargetsMissing, "targets the load balancer refused: %d", refused+1)
	}

	recorder.Event(svc, corev1.EventTypeWarning, controller.ReasonCertificateFailed, "the managed certificate cannot be issued")

	require.Eventually(t, func() bool { return slices.Contains(sink.reasons(), controller.ReasonCertificateFailed) },
		5*time.Second, 10*time.Millisecond, "the warnings of one reason used up the allowance of another")

	written := 0
	for _, reason := range sink.reasons() {
		if reason == controller.ReasonTargetsMissing {
			written++
		}
	}

	assert.Less(t, written, sent, "the first reason was never held back, so its allowance was never used up")
}

func TestEventRecorderWritesNothingOnceStopped(t *testing.T) {
	t.Parallel()

	sink := &eventSink{}
	recorder, stop := controller.NewRecorder(sink, scheme.Scheme)

	recorder.Event(lbService("web"), corev1.EventTypeWarning, controller.ReasonTargetsMissing, "before the stop")
	require.Eventually(t, func() bool { return slices.Contains(sink.reasons(), controller.ReasonTargetsMissing) }, 5*time.Second, 10*time.Millisecond)

	stop()

	recorder.Event(lbService("web"), corev1.EventTypeWarning, controller.ReasonCertificateFailed, "after the stop")
	assert.Never(t, func() bool { return slices.Contains(sink.reasons(), controller.ReasonCertificateFailed) }, 300*time.Millisecond, 10*time.Millisecond,
		"the recorder still writes after it was stopped")
}

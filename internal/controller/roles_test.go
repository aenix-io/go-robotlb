package controller_test

import (
	"context"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/aenix-io/go-robotlb/internal/annotations"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// requireReconciled asserts the service got the finalizer and its balancer
// was reconciled.
func requireReconciled(t *testing.T, h *harness, name string) {
	t.Helper()

	_, err := h.run(t, name)
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile"}, h.balancers.Calls())
	assert.Contains(t, h.service(t, name).Finalizers, controller.Finalizer)
}

// requireUntouched asserts the reconcile made no Hetzner call and wrote
// nothing.
func requireUntouched(t *testing.T, h *harness, name string, before *corev1.Service) {
	t.Helper()

	result, err := h.run(t, name)
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
	assert.Empty(t, h.balancers.Calls(), "Hetzner calls")
	assert.Empty(t, h.writes, "writes to the API server")
	assert.Empty(t, h.recorder.Events(), "events")

	after := h.service(t, name)
	assert.Equal(t, before.Finalizers, after.Finalizers)
	assert.Equal(t, before.Status, after.Status)
}

func TestServiceOfTheConfiguredClassIsReconciled(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web"))))
	requireReconciled(t, h, "web")
}

func TestServiceOfClassRobotlbIsReconciled(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", withClass("robotlb")))))
	requireReconciled(t, h, "web")
}

func TestServiceWithoutClassIsReconciledWhenUnclassedServicesAreHandled(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", withoutClass))))
	requireReconciled(t, h, "web")
}

func TestServiceWhoseProxyLabelEqualsTheConfiguredNameIsReconciled(t *testing.T) {
	t.Parallel()

	for name, class := range map[string]func(*corev1.Service){
		"configured class": withClass(ownClass),
		"class robotlb":    withClass("robotlb"),
		"no class":         withoutClass,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc := lbService("web", class, withProxyLabel("edge-proxy"))
			h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--service-proxy-name=edge-proxy"))
			requireReconciled(t, h, "web")
		})
	}
}

func TestServiceTheClusterProxyDoesNotServeGetsNoRequestNoFinalizerNoStatusAndNoEvent(t *testing.T) {
	t.Parallel()

	unlabelled := func(*corev1.Service) {}

	for name, c := range map[string]struct {
		setting string
		label   func(*corev1.Service)
	}{
		"unset, labelled":             {"", withProxyLabel("edge-proxy")},
		"unset, labelled empty":       {"", withProxyLabel("")},
		"set, no label":               {"edge-proxy", unlabelled},
		"set, labelled empty":         {"edge-proxy", withProxyLabel("")},
		"set, another name":           {"edge-proxy", withProxyLabel("other-proxy")},
		"set, the name in other case": {"edge-proxy", withProxyLabel("Edge-Proxy")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc := lbService("web", c.label, withIngress("192.0.2.1"))
			h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--service-proxy-name="+c.setting))
			requireUntouched(t, h, "web", svc)
		})
	}
}

func TestServiceOfAnotherClassIsUntouchedWhateverItsProxyLabel(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withClass("example.com/other"), withProxyLabel("edge-proxy"), withIngress("192.0.2.1"))
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--service-proxy-name=edge-proxy"))
	requireUntouched(t, h, "web", svc)
}

func TestServiceOfAnotherClassGetsNoRequestNoFinalizerNoStatusAndNoEvent(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withClass("example.com/other"), withIngress("192.0.2.1"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireUntouched(t, h, "web", svc)
}

func TestServiceWithoutClassIsUntouchedWhenUnclassedServicesAreNotHandled(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))
	requireUntouched(t, h, "web", svc)
}

func TestServiceThatIsNotALoadBalancerGetsNoFinalizer(t *testing.T) {
	t.Parallel()

	svc := lbService("web", func(svc *corev1.Service) { svc.Spec.Type = corev1.ServiceTypeNodePort })
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireUntouched(t, h, "web", svc)
}

func TestDeletingServiceWithoutOurFinalizerIsUntouched(t *testing.T) {
	t.Parallel()

	svc := lbService("web", deleting, withFinalizers(otherFin))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireUntouched(t, h, "web", svc)
}

func TestMissingServiceIsNotAnError(t *testing.T) {
	t.Parallel()

	h := newHarness(t, threeNodes())
	result, err := h.run(t, "gone")
	require.NoError(t, err)
	assert.Equal(t, ctrl.Result{}, result)
	assert.Empty(t, h.balancers.Calls())
}

// requireReleased asserts the balancers of the service were released and
// only our finalizer is gone.
func requireReleased(t *testing.T, h *harness, svc *corev1.Service) *corev1.Service {
	t.Helper()

	_, err := h.run(t, svc.Name)
	require.NoError(t, err)
	assert.Equal(t, []string{"release"}, h.balancers.Calls())
	assert.Equal(t, []string{string(svc.UID)}, h.balancers.releases)

	// Every service here carries another finalizer, so it is never gone.
	var after corev1.Service

	require.NoError(t, h.client.Get(t.Context(), client.ObjectKeyFromObject(svc), &after))
	assert.Equal(t, []string{otherFin}, after.Finalizers, "only our finalizer goes, the others keep their order")

	return &after
}

func TestDeletedServiceIsReleasedAndLosesOnlyOurFinalizer(t *testing.T) {
	t.Parallel()

	svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireReleased(t, h, svc)
}

// ours are the addresses of the service's balancers that Release hands
// the hook.
var ours = []string{balancer.IPv4, balancer.IPv6, balancer.PrivateIP, "10.1.0.2"}

func TestServiceThatStopsBeingALoadBalancerIsReleasedAndItsStatusLeftAlone(t *testing.T) {
	t.Parallel()

	// The API server clears the status itself when the type changes.
	svc := lbService("web", withFinalizers(controller.Finalizer, otherFin),
		func(svc *corev1.Service) {
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.LoadBalancerClass = nil
		})
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	h.balancers.addresses = ours
	requireReleased(t, h, svc)
	assert.NotContains(t, h.writes, "status")
}

func TestReleaseOfAServiceOfAnotherClassKeepsOtherControllersIngress(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress("203.0.113.50"),
		withClass("example.com/other"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	h.balancers.addresses = ours
	after := requireReleased(t, h, svc)
	assert.Equal(t, svc.Status, after.Status)
	assert.NotContains(t, h.writes, "status")
}

func TestReleaseClearsOnlyTheIngressEntriesOfTheServicesBalancers(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		change func(*corev1.Service)
		args   []string
	}{
		"another class":                         {withClass("example.com/other"), nil},
		"no class, unclassed no longer handled": {withoutClass, []string{"--handle-unclassed=false"}},
	} {
		svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), c.change,
			withIngress(balancer.IPv4, "203.0.113.50", balancer.IPv6, "10.1.0.2"))
		h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs(c.args...))
		h.balancers.addresses = ours

		after := requireReleased(t, h, svc)
		assert.Equal(t, []corev1.LoadBalancerIngress{{IP: "203.0.113.50"}}, after.Status.LoadBalancer.Ingress, name)
	}
}

func TestDeletedServiceIsReleasedAndItsStatusLeftAlone(t *testing.T) {
	t.Parallel()

	for name, class := range map[string]func(*corev1.Service){
		"configured class":                      withClass(ownClass),
		"no class, unclassed no longer handled": withoutClass,
	} {
		svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), class)
		h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))
		h.balancers.addresses = ours
		after := requireReleased(t, h, svc)
		assert.Equal(t, svc.Status, after.Status, name)
		assert.NotContains(t, h.writes, "status", name)
	}
}

func TestServiceWithoutClassIsReleasedAndItsStatusClearedWhenUnclassedServicesStopBeingHandled(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))
	h.balancers.addresses = ours
	after := requireReleased(t, h, svc)
	assert.Empty(t, after.Status.LoadBalancer.Ingress)
}

func TestOwnedServiceTheClusterProxyStopsServingIsReleasedAndItsStatusCleared(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		setting string
		label   func(*corev1.Service)
	}{
		"label added":                         {"", withProxyLabel("edge-proxy")},
		"setting changed, no label":           {"edge-proxy", func(*corev1.Service) {}},
		"setting changed, label of old value": {"edge-proxy", withProxyLabel("other-proxy")},
		"label added to a paused service": {"", func(svc *corev1.Service) {
			withProxyLabel("edge-proxy")(svc)
			paused("true")(svc)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), c.label,
				withIngress(balancer.IPv4, "203.0.113.50"))
			h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--service-proxy-name="+c.setting))
			h.balancers.addresses = ours

			after := requireReleased(t, h, svc)
			assert.Equal(t, []corev1.LoadBalancerIngress{{IP: "203.0.113.50"}}, after.Status.LoadBalancer.Ingress)
		})
	}
}

func TestFailedStatusClearDeletesNothingAndTheRetryClearsIt(t *testing.T) {
	t.Parallel()

	failOnce := true
	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"), withInterceptor(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			if failOnce {
				failOnce = false

				return errors.New("status patch refused")
			}

			return c.SubResource(sub).Patch(ctx, obj, p, opts...)
		},
	}))
	h.balancers.addresses = ours

	_, err := h.run(t, "web")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status patch refused")
	assert.Empty(t, h.balancers.releases, "the balancers were deleted while the status still names them")
	assert.Contains(t, h.service(t, "web").Finalizers, controller.Finalizer)
	assert.Contains(t, requireEvents(t, h, controller.ReasonSyncFailed, 1)[0].Note, "status patch refused")

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{string(svc.UID)}, h.balancers.releases)
	assert.Empty(t, h.service(t, "web").Status.LoadBalancer.Ingress)
	assert.Equal(t, []string{otherFin}, h.service(t, "web").Finalizers)
}

func TestReleaseThatFindsNoBalancerLeavesTheStatusAsItIs(t *testing.T) {
	t.Parallel()

	// The balancer was deleted or unlabelled by hand, so nothing tells its
	// address from one another controller wrote.
	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))

	after := requireReleased(t, h, svc)
	assert.Equal(t, svc.Status, after.Status)
	assert.NotContains(t, h.writes, "status")
}

func TestReleaseKeepsAnIngressEntryWrittenMeanwhile(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress(balancer.IPv4), withClass("example.com/other"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	h.balancers.addresses = ours

	// The other controller publishes its address while the release lists
	// the balancers.
	h.balancers.beforeCall = func() {
		h.balancers.beforeCall = nil
		written := h.service(t, "web")
		written.Status.LoadBalancer.Ingress = append(written.Status.LoadBalancer.Ingress, corev1.LoadBalancerIngress{IP: "203.0.113.50"})
		require.NoError(t, h.client.Status().Update(t.Context(), written))
	}

	result, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Positive(t, result.RequeueAfter, "the conflict was not retried")
	assert.Empty(t, h.balancers.releases)

	_, err = h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{string(svc.UID)}, h.balancers.releases)

	after := h.service(t, "web")
	assert.Equal(t, []corev1.LoadBalancerIngress{{IP: "203.0.113.50"}}, after.Status.LoadBalancer.Ingress)
	assert.Equal(t, []string{otherFin}, after.Finalizers)
}

func TestReleaseIgnoresAnnotationsThatDoNotParse(t *testing.T) {
	t.Parallel()

	svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer),
		withAnnotations("robotlb/lb-retries", "many", "robotlb/node-selector", "!!"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireReleased(t, h, svc)
}

func TestReleaseThatFailsKeepsTheFinalizerAndRaisesAnEvent(t *testing.T) {
	t.Parallel()

	svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	h.balancers.releaseErr = hetzner.NewForeignBalancerError("web.shop", "uid-other")

	_, err := h.run(t, "web")
	require.Error(t, err)
	assert.Equal(t, []string{otherFin, controller.Finalizer}, h.service(t, "web").Finalizers)
	requireEvents(t, h, controller.ReasonSyncFailed, 1)
}

func TestReleaseForgetsTheMemo(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(controller.Finalizer), withClass("example.com/other"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	h.memo.Record(svc.UID, "fingerprint", h.now, 300e9)

	_, err := h.run(t, "web")
	require.NoError(t, err)

	_, unchanged := h.memo.Unchanged(svc.UID, "fingerprint", h.now)
	assert.False(t, unchanged, "a released service keeps a memo record")
}

func TestFinalizerIsAddedBeforeTheFirstHetznerCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", withFinalizers(otherFin)))))
	h.balancers.beforeCall = func() {
		var svc corev1.Service

		require.NoError(t, h.client.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: "web"}, &svc))
		assert.Contains(t, svc.Finalizers, controller.Finalizer, "Hetzner was called before the finalizer was stored")
	}

	_, err := h.run(t, "web")
	require.NoError(t, err)
	assert.Equal(t, []string{"reconcile"}, h.balancers.Calls())
	assert.Equal(t, []string{otherFin, controller.Finalizer}, h.service(t, "web").Finalizers,
		"ours is appended, the others keep their order")
}

// A concurrent write shows as a conflict of the optimistic lock; the
// reconcile then retries instead of overwriting the finalizers.
func TestFinalizerWritesUseTheOptimisticLock(t *testing.T) {
	t.Parallel()

	// Adding the finalizer comes before any Hetzner request and keeps the
	// quick retry; removing it follows a release and backs off.
	for svc, second := range map[*corev1.Service]time.Duration{
		lbService("add", withFinalizers(otherFin)):                                    time.Second,
		lbService("remove", deleting, withFinalizers(otherFin, controller.Finalizer)): 2 * time.Second,
	} {
		h := newHarness(t, objects(threeNodes(), objs(svc)), withInterceptor(interceptor.Funcs{
			Patch: func(_ context.Context, _ client.WithWatch, obj client.Object, patch client.Patch, _ ...client.PatchOption) error {
				data, err := patch.Data(obj)
				require.NoError(t, err)
				assert.Contains(t, string(data), `"resourceVersion"`, "the finalizer patch carries no resourceVersion")

				return apierrors.NewConflict(schema.GroupResource{Resource: "services"}, obj.GetName(), nil)
			},
		}))

		result, err := h.run(t, svc.Name)
		require.NoError(t, err, svc.Name)
		assert.Equal(t, time.Second, result.RequeueAfter, "%s: the first conflict is retried", svc.Name)
		assert.Equal(t, svc.Finalizers, h.service(t, svc.Name).Finalizers, svc.Name)
		assert.NotContains(t, h.balancers.Calls(), "reconcile", "%s: Hetzner was called without the finalizer", svc.Name)
		assert.Empty(t, h.recorder.Events(), "%s: a conflict is not a failure", svc.Name)

		result, err = h.run(t, svc.Name)
		require.NoError(t, err, svc.Name)
		assert.Equal(t, second, result.RequeueAfter, "%s: the second conflict", svc.Name)
	}
}

func paused(value string) func(*corev1.Service) {
	return withAnnotations(annotations.Paused, value)
}

func TestPausedServiceGetsNoRequestNoFinalizerNoStatusAndNoEvent(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web", paused("false")))))
	requireReconciled(t, h, "web")

	for name, svc := range map[string]*corev1.Service{
		"not ours yet":            lbService("web", paused("true"), withIngress("192.0.2.1")),
		"ours":                    lbService("web", paused("true"), withIngress("192.0.2.1"), withFinalizers(otherFin, controller.Finalizer)),
		"with broken annotations": lbService("web", paused("true"), withAnnotations(annotations.Retries, "many")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, objects(threeNodes(), objs(svc)))
			requireUntouched(t, h, "web", svc)
		})
	}
}

func TestPausedServiceIsStillReleasedWhenDeletedOrNoLongerServed(t *testing.T) {
	t.Parallel()

	for name, svc := range map[string]*corev1.Service{
		"deleted":          lbService("web", paused("true"), deleting, withFinalizers(otherFin, controller.Finalizer)),
		"of another class": lbService("web", paused("true"), withClass("example.com/other"), withFinalizers(otherFin, controller.Finalizer)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, objects(threeNodes(), objs(svc)))
			requireReleased(t, h, svc)
		})
	}
}

func TestFirstReconcileAfterThePauseIsNotSkippedByTheMemo(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objects(threeNodes(), objs(lbService("web"))))
	reconcileWith := func(annotationValues map[string]string) {
		svc := h.service(t, "web")
		svc.Annotations = annotationValues
		require.NoError(t, h.client.Update(t.Context(), svc))

		_, err := h.run(t, "web")
		require.NoError(t, err)
	}

	reconcileWith(nil)
	reconcileWith(nil)
	require.Equal(t, []string{"reconcile"}, h.balancers.Calls(), "the memo does not skip an unchanged service")

	reconcileWith(map[string]string{annotations.Paused: "true"})
	require.Equal(t, []string{"reconcile"}, h.balancers.Calls(), "the paused service was reconciled")

	// Removing the annotation, not setting it to false, gives back the
	// fingerprint the memo recorded before the pause.
	reconcileWith(nil)
	assert.Equal(t, []string{"reconcile", "reconcile"}, h.balancers.Calls(), "the first reconcile after the pause was skipped")
}

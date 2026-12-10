package controller_test

import (
	"context"
	"testing"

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

func TestServiceThatStopsBeingALoadBalancerIsReleasedAndItsStatusLeftAlone(t *testing.T) {
	t.Parallel()

	// The API server clears the status itself when the type changes.
	svc := lbService("web", withFinalizers(controller.Finalizer, otherFin),
		func(svc *corev1.Service) {
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.LoadBalancerClass = nil
		})
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	requireReleased(t, h, svc)
	assert.NotContains(t, h.writes, "status")
}

func TestServiceThatTakesAnotherClassIsReleasedAndItsStatusLeftAlone(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress("192.0.2.1"),
		withClass("example.com/other"))
	h := newHarness(t, objects(threeNodes(), objs(svc)))
	after := requireReleased(t, h, svc)
	assert.Equal(t, svc.Status, after.Status)
	assert.NotContains(t, h.writes, "status")
}

func TestDeletedServiceIsReleasedAndItsStatusLeftAlone(t *testing.T) {
	t.Parallel()

	for name, class := range map[string]func(*corev1.Service){
		"configured class":                      withClass(ownClass),
		"no class, unclassed no longer handled": withoutClass,
	} {
		svc := lbService("web", deleting, withFinalizers(otherFin, controller.Finalizer), withIngress("192.0.2.1"), class)
		h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))
		after := requireReleased(t, h, svc)
		assert.Equal(t, svc.Status, after.Status, name)
	}
}

func TestServiceWithoutClassIsReleasedAndItsStatusClearedWhenUnclassedServicesStopBeingHandled(t *testing.T) {
	t.Parallel()

	svc := lbService("web", withFinalizers(otherFin, controller.Finalizer), withIngress("192.0.2.1"), withoutClass)
	h := newHarness(t, objects(threeNodes(), objs(svc)), withArgs("--handle-unclassed=false"))
	after := requireReleased(t, h, svc)
	assert.Empty(t, after.Status.LoadBalancer.Ingress)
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

	for _, svc := range []*corev1.Service{
		lbService("add", withFinalizers(otherFin)),
		lbService("remove", deleting, withFinalizers(otherFin, controller.Finalizer)),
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
		assert.Positive(t, result.RequeueAfter, "%s: a conflict is retried", svc.Name)
		assert.Equal(t, svc.Finalizers, h.service(t, svc.Name).Finalizers, svc.Name)
		assert.NotContains(t, h.balancers.Calls(), "reconcile", "%s: Hetzner was called without the finalizer", svc.Name)
		assert.Empty(t, h.recorder.Events(), "%s: a conflict is not a failure", svc.Name)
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

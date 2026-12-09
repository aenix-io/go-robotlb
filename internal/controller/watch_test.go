package controller_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/aenix-io/go-robotlb/internal/controller"
)

func TestNodeHeartbeatReadinessAndCordoningEnqueueNothing(t *testing.T) {
	t.Parallel()

	before := node("node-a", "203.0.113.10", "10.0.0.10")
	after := before.DeepCopy()
	after.ResourceVersion = "2"
	after.Spec.Unschedulable = true
	after.Status.Conditions = []corev1.NodeCondition{{
		Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastHeartbeatTime: metav1.Now(),
	}}

	assert.False(t, controller.NodePredicate().Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}))
}

func TestNodeChangesThatMoveTargetsEnqueue(t *testing.T) {
	t.Parallel()

	before := node("node-a", "203.0.113.10", "10.0.0.10")
	relabelled := before.DeepCopy()
	relabelled.Labels["role"] = "edge"

	predicate := controller.NodePredicate()
	assert.True(t, predicate.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: relabelled}))
	assert.True(t, predicate.Create(event.CreateEvent{Object: before}))
	assert.True(t, predicate.Delete(event.DeleteEvent{Object: before}))
}

func TestEndpointSliceChurnOnTheSameNodesEnqueuesNothing(t *testing.T) {
	t.Parallel()

	before := slice("web", "web-1", true, "node-a", "node-b")
	after := before.DeepCopy()
	after.Endpoints[0].Addresses = []string{"10.244.9.9"}
	after.Endpoints = append(after.Endpoints, discoveryv1.Endpoint{
		Addresses: []string{"10.244.9.10"}, NodeName: new("node-a"),
		Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
	})

	assert.False(t, controller.SlicePredicate().Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}))
}

func TestEndpointSliceChangesOfTheNodeSetEnqueue(t *testing.T) {
	t.Parallel()

	before := slice("web", "web-1", true, "node-a")
	moved := slice("web", "web-1", true, "node-b")

	predicate := controller.SlicePredicate()
	assert.True(t, predicate.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: moved}))
	assert.True(t, predicate.Create(event.CreateEvent{Object: before}))
	assert.True(t, predicate.Delete(event.DeleteEvent{Object: before}))
}

func requests(names ...string) []reconcile.Request {
	all := make([]reconcile.Request, 0, len(names))
	for _, name := range names {
		all = append(all, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: namespace, Name: name}})
	}

	return all
}

func TestNodeEventEnqueuesEveryServiceThatIsOursOrOwned(t *testing.T) {
	t.Parallel()

	h := newHarness(t, objs(
		lbService("ours"),
		lbService("robotlb", withClass("robotlb")),
		lbService("owned", withClass("example.com/other"), withFinalizers(controller.Finalizer)),
		lbService("foreign", withClass("example.com/other")),
		lbService("plain", func(svc *corev1.Service) {
			svc.Spec.Type = corev1.ServiceTypeClusterIP
			svc.Spec.LoadBalancerClass = nil
		}),
	))

	got := h.reconcile.RequestsForNode(t.Context(), node("node-a", "203.0.113.10", "10.0.0.10"))
	assert.ElementsMatch(t, requests("ours", "robotlb", "owned"), got)
}

func TestEndpointSliceEventEnqueuesItsService(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	assert.Equal(t, requests("web"), h.reconcile.RequestsForSlice(t.Context(), slice("web", "web-1", true, "node-a")))
	assert.Empty(t, h.reconcile.RequestsForSlice(t.Context(), &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{Name: "orphan", Namespace: namespace},
	}))
}

func TestFailuresBackOffFromFiveSecondsToFiveMinutes(t *testing.T) {
	t.Parallel()

	limiter := controller.RateLimiter()
	item := requests("web")[0]

	delays := make([]time.Duration, 0, 9)
	for range 9 {
		delays = append(delays, limiter.When(item))
	}

	assert.Equal(t, []time.Duration{
		5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second,
		160 * time.Second, 300 * time.Second, 300 * time.Second, 300 * time.Second,
	}, delays)

	other := requests("api")[0]
	assert.Equal(t, 5*time.Second, limiter.When(other), "services back off on their own")

	limiter.Forget(item)
	assert.Equal(t, 5*time.Second, limiter.When(item), "a success starts the delay short again")
}

func TestLeaseIsNamedAfterTheLeaderElectionID(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, "--leader-elect", "--leader-election-id=robotlb-west", "--leader-election-namespace=robotlb")
	options := controller.ManagerOptions(cfg)
	require.True(t, options.LeaderElection)
	assert.Equal(t, "robotlb-west", options.LeaderElectionID)
	assert.Equal(t, "robotlb", options.LeaderElectionNamespace)
}

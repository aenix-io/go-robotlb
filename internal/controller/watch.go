package controller

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/aenix-io/go-robotlb/internal/targets"
)

const (
	firstRetry = 5 * time.Second
	lastRetry  = 5 * time.Minute
)

// RateLimiter backs a failing Service off from five seconds to five
// minutes; a success resets it.
func RateLimiter() workqueue.TypedRateLimiter[reconcile.Request] {
	return workqueue.NewTypedItemExponentialFailureRateLimiter[reconcile.Request](firstRetry, lastRetry)
}

// NodePredicate passes a node update only when it changes which nodes a
// balancer targets or at which addresses.
func NodePredicate() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		previous, okPrevious := e.ObjectOld.(*corev1.Node)
		current, okCurrent := e.ObjectNew.(*corev1.Node)

		return !okPrevious || !okCurrent || targets.NodeChanged(previous, current)
	}}
}

// SlicePredicate passes an EndpointSlice update only when it moves the
// ready endpoints to other nodes.
func SlicePredicate() predicate.Predicate {
	return predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		previous, okPrevious := e.ObjectOld.(*discoveryv1.EndpointSlice)
		current, okCurrent := e.ObjectNew.(*discoveryv1.EndpointSlice)

		return !okPrevious || !okCurrent || targets.SliceChanged(previous, current)
	}}
}

// RequestsForNode returns every Service the controller serves or owns: a
// node can be a target of any of them.
func (r *ServiceReconciler) RequestsForNode(ctx context.Context, _ client.Object) []reconcile.Request {
	var services corev1.ServiceList

	err := r.Client.List(ctx, &services)
	if err != nil {
		log.FromContext(ctx).Error(err, "failed to list the services a node change affects")

		return nil
	}

	var requests []reconcile.Request

	for i := range services.Items {
		svc := &services.Items[i]
		if r.serves(svc) || controllerutil.ContainsFinalizer(svc, Finalizer) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(svc)})
		}
	}

	return requests
}

// RequestsForSlice returns the Service of an EndpointSlice.
func (*ServiceReconciler) RequestsForSlice(_ context.Context, object client.Object) []reconcile.Request {
	name := object.GetLabels()[discoveryv1.LabelServiceName]
	if name == "" {
		return nil
	}

	return []reconcile.Request{{Namespace: object.GetNamespace(), Name: name}}
}

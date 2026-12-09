package controller

import (
	"context"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
)

// ServiceReconciler reconciles Services of type LoadBalancer.
type ServiceReconciler struct {
	client.Client
}

// Reconcile is a stub that leaves every Service as it is.
func (*ServiceReconciler) Reconcile(context.Context, ctrl.Request) (ctrl.Result, error) {
	return ctrl.Result{}, nil
}

// SetupWithManager registers the reconciler for Services with mgr.
func (r *ServiceReconciler) SetupWithManager(mgr ctrl.Manager, maxConcurrentReconciles int) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Service{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: maxConcurrentReconciles}).
		Complete(r)

	return errors.Wrap(err, "failed to set up the service controller")
}

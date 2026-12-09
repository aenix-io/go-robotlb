// Package controller runs the controller-runtime manager and the Service
// reconciler.
package controller

import (
	"context"

	"github.com/cockroachdb/errors"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/aenix-io/go-robotlb/internal/config"
)

// LeaderElectionID is the name of the Lease replicas compete for.
const LeaderElectionID = "robotlb-leader"

// Run starts the manager with the Service reconciler, its health and
// readiness probes, and leader election when cfg asks for it, and blocks
// until ctx is done.
func Run(ctx context.Context, restConfig *rest.Config, cfg *config.Config) error {
	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Metrics:                 server.Options{BindAddress: cfg.MetricsBindAddress},
		HealthProbeBindAddress:  cfg.HealthProbeBindAddress,
		LeaderElection:          cfg.LeaderElect,
		LeaderElectionID:        LeaderElectionID,
		LeaderElectionNamespace: cfg.LeaderElectionNamespace,
		// The process exits right after the manager stops, so handing the
		// lease over at once is safe and spares the next leader the wait.
		LeaderElectionReleaseOnCancel: true,
		Client:                        client.Options{FieldValidation: "Warn"},
	})
	if err != nil {
		return errors.Wrap(err, "failed to create manager")
	}

	reconciler := &ServiceReconciler{Client: mgr.GetClient()}

	err = reconciler.SetupWithManager(mgr, cfg.MaxConcurrentReconciles)
	if err != nil {
		return err
	}

	err = mgr.AddHealthzCheck("healthz", healthz.Ping)
	if err != nil {
		return errors.Wrap(err, "failed to set up health check")
	}

	err = mgr.AddReadyzCheck("readyz", healthz.Ping)
	if err != nil {
		return errors.Wrap(err, "failed to set up ready check")
	}

	return errors.Wrap(mgr.Start(ctx), "failed to start manager")
}

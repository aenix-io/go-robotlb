// Package controller runs the controller-runtime manager and the Service
// reconciler.
package controller

import (
	"context"
	"log/slog"
	"slices"

	"github.com/cockroachdb/errors"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/internal/memo"
)

// RecorderName is the reporting controller of every event.
const RecorderName = "robotlb"

// ManagerOptions returns the manager options cfg asks for.
func ManagerOptions(cfg *config.Config) ctrl.Options {
	return ctrl.Options{
		Metrics:                 server.Options{BindAddress: cfg.MetricsBindAddress},
		HealthProbeBindAddress:  cfg.HealthProbeBindAddress,
		LeaderElection:          cfg.LeaderElect,
		LeaderElectionID:        cfg.LeaderElectionID,
		LeaderElectionNamespace: cfg.LeaderElectionNamespace,
		// The process exits right after the manager stops, so handing the
		// lease over at once is safe and spares the next leader the wait.
		LeaderElectionReleaseOnCancel: true,
		Client:                        client.Options{FieldValidation: "Warn"},
	}
}

// Setup registers with mgr the Service reconciler, which drives balancers,
// and the health and readiness checks.
func Setup(mgr ctrl.Manager, cfg *config.Config, balancers hetzner.Balancers) error {
	reconciler := &ServiceReconciler{
		Client:    mgr.GetClient(),
		Balancers: balancers,
		Recorder:  mgr.GetEventRecorder(RecorderName),
		Config:    cfg,
		Memo:      &memo.Memo{},
		Metrics:   NewServiceMetrics(metrics.Registry),
	}

	err := reconciler.SetupWithManager(mgr)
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

	return nil
}

// NewBalancers returns the Hetzner Cloud client for cfg, which talks to the
// configured endpoint, logs to the default logger and counts its requests
// in the manager's metrics; opts come last and override. The client places
// a new balancer at the location of the spec, else at the location of its
// Primary IP, else in the zone of its network, else in hel1; serves a
// listener on port 80 until a redirect to HTTPS can take the port; and
// leaves a managed certificate that another balancer uses.
func NewBalancers(cfg *config.Config, opts ...hetzner.Option) *hetzner.Client {
	defaults := []hetzner.Option{hetzner.WithLogger(slog.Default()), hetzner.WithMetrics(metrics.Registry)}
	if cfg.HCloudEndpoint != "" {
		defaults = append(defaults, hetzner.WithEndpoint(cfg.HCloudEndpoint))
	}

	return hetzner.New(string(cfg.HCloudToken), slices.Concat(defaults, opts)...)
}

// Run starts the manager with the Service reconciler, its health and
// readiness probes, and leader election when cfg asks for it, and blocks
// until ctx is done. version is the build version every Hetzner Cloud
// request reports in its User-Agent.
func Run(ctx context.Context, restConfig *rest.Config, cfg *config.Config, version string) error {
	mgr, err := ctrl.NewManager(restConfig, ManagerOptions(cfg))
	if err != nil {
		return errors.Wrap(err, "failed to create manager")
	}

	err = Setup(mgr, cfg, NewBalancers(cfg, hetzner.WithVersion(version)))
	if err != nil {
		return err
	}

	return errors.Wrap(mgr.Start(ctx), "failed to start manager")
}

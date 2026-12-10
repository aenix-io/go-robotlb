// Package controller runs the controller-runtime manager and the Service
// reconciler.
package controller

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/record"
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

// Setup registers with mgr the Service reconciler, which drives balancers
// and raises its events through recorder, and the health and readiness
// checks.
func Setup(mgr ctrl.Manager, cfg *config.Config, balancers hetzner.Balancers, recorder record.EventRecorder) error {
	reconciler := &ServiceReconciler{
		Client:    mgr.GetClient(),
		Balancers: balancers,
		Recorder:  recorder,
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

// NewEventRecorder returns the recorder of every event the controller
// raises, which writes core/v1 events through restConfig, and the function
// that stops it. Stop it only once the manager has stopped, so that the
// reconciles that finish meanwhile can still raise their events.
func NewEventRecorder(restConfig *rest.Config, scheme *runtime.Scheme) (record.EventRecorder, func(), error) {
	clientset, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to create the events client")
	}

	recorder, stop := newRecorder(&typedcorev1.EventSinkImpl{Interface: clientset.CoreV1().Events("")}, scheme)

	return recorder, stop, nil
}

// newRecorder returns a recorder that writes to sink and the function that
// stops it.
func newRecorder(sink record.EventSink, scheme *runtime.Scheme) (record.EventRecorder, func()) {
	broadcaster := newBroadcaster()
	broadcaster.StartRecordingToSink(sink)

	return broadcaster.NewRecorder(scheme, corev1.EventSource{Component: RecorderName}), broadcaster.Shutdown
}

// newBroadcaster returns the broadcaster of the controller's events, whose
// spam filter keys on the reason too (M-K1).
func newBroadcaster() record.EventBroadcaster {
	return record.NewBroadcaster(record.WithCorrelatorOptions(record.CorrelatorOptions{
		SpamKeyFunc: func(event *corev1.Event) string {
			object := event.InvolvedObject

			return strings.Join([]string{
				event.Source.Component, event.Source.Host, object.APIVersion, object.Kind,
				object.Namespace, object.Name, string(object.UID), event.Type, event.Reason,
			}, "/")
		},
	}))
}

// NewBalancers returns the Hetzner Cloud client for cfg, which talks to the
// configured endpoint, logs to the default logger and counts its requests
// in the manager's metrics; opts come last and override. What the client
// does with a balancer is hetzner.Client's, and docs/dev/contract.md pins
// it.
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

	recorder, stopEvents, err := NewEventRecorder(restConfig, mgr.GetScheme())
	if err != nil {
		return err
	}

	defer stopEvents()

	err = Setup(mgr, cfg, NewBalancers(cfg, hetzner.WithVersion(version)), recorder)
	if err != nil {
		return err
	}

	return errors.Wrap(mgr.Start(ctx), "failed to start manager")
}

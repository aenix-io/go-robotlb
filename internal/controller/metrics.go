package controller

import (
	"sync"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// ServiceMetrics are the service gauges of this controller process, updated
// by reconciles and cleared by release or name-based cleanup.
type ServiceMetrics struct {
	balancers, missing, dropped, pending, failed, conflicts prometheus.Gauge

	mu       sync.Mutex
	services map[types.UID]serviceState
	// conflicting is kept apart from services so that a service waiting on a
	// write conflict does not count as having a balancer.
	conflicting map[types.UID]struct{}
}

// serviceState is what a service adds to the gauges besides its balancer.
type serviceState struct {
	missing, pending, failed bool
	dropped                  int
}

// gaugeScope ends the help of each service gauge that a successful
// reconcile sets with when a service counts in it.
const gaugeScope = " A successful reconcile in this process sets what a service adds here. An owned paused Service with a published address that this process does not know yet counts only as having a balancer. A release that gets through its Hetzner Cloud calls or a deleted or no longer served Service forgotten by name removes it."

// NewServiceMetrics registers the service gauges in registry, or takes the
// ones another reconciler of the process registered there; each adds its
// own services to them.
func NewServiceMetrics(registry prometheus.Registerer) *ServiceMetrics {
	return &ServiceMetrics{
		balancers:   gauge(registry, "robotlb_balancers_managed", "Services that have a load balancer."+gaugeScope),
		missing:     gauge(registry, "robotlb_services_targets_missing", "Services whose load balancer refused some of their targets."+gaugeScope),
		dropped:     gauge(registry, "robotlb_targets_dropped", "Wanted IP targets the limit of the balancer type left out, summed over the services."+gaugeScope),
		pending:     gauge(registry, "robotlb_certificates_pending", "Services whose managed certificate is not issued yet and that do not count as failed."+gaugeScope),
		failed:      gauge(registry, "robotlb_certificates_failed", "Services whose managed certificate a successful reconcile found failed or refused, until it is issued or the domains change; a restart, a change of leader, a completed release or name-based cleanup forgets the failure."+gaugeScope),
		conflicts:   gauge(registry, "robotlb_services_status_conflicts", "Services that had a reconcile fail only on a status write conflict, or a release fail only on a conflict clearing the status or removing the finalizer, since their last successful reconcile; an unrelated failure or a pause leaves them counted. A release that gets through its Hetzner Cloud calls forgets them unless its finalizer removal then conflicts; name-based cleanup, a restart or a change of leader forgets them too."),
		services:    map[types.UID]serviceState{},
		conflicting: map[types.UID]struct{}{},
	}
}

func gauge(registry prometheus.Registerer, name, help string) prometheus.Gauge {
	fresh := prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: help})

	var registered prometheus.AlreadyRegisteredError

	err := registry.Register(fresh)
	if errors.As(err, &registered) {
		existing, ok := registered.ExistingCollector.(prometheus.Gauge)
		if ok {
			return existing
		}
	}

	return fresh
}

// observe counts the service with uid as result left it, failed while the
// issuance of its managed certificate counts as failed.
func (m *ServiceMetrics) observe(uid types.UID, result *hetzner.Result, failed bool) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.resolve(uid)

	old, known := m.services[uid]
	if !known {
		m.balancers.Inc()
	}

	now := serviceState{
		missing: result.TargetsRefused > 0,
		pending: result.CertificatePending && !failed,
		failed:  failed,
		dropped: result.TargetsDropped,
	}
	m.services[uid] = now
	m.add(now, 1)
	m.add(old, -1)
}

// observePaused counts a paused Service that carries the finalizer and has
// a published address as having a balancer only when its UID is not known.
func (m *ServiceMetrics) observePaused(svc *corev1.Service) {
	if m == nil || len(svc.Status.LoadBalancer.Ingress) == 0 || !controllerutil.ContainsFinalizer(svc, Finalizer) {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, known := m.services[svc.UID]; known {
		return
	}

	m.services[svc.UID] = serviceState{}
	m.balancers.Inc()
}

func (m *ServiceMetrics) forget(uid types.UID) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.resolve(uid)

	old, known := m.services[uid]
	if !known {
		return
	}

	delete(m.services, uid)
	m.balancers.Dec()
	m.add(old, -1)
}

// conflict counts the service with uid as waiting on a conflict on a status
// write or on the finalizer removal of a release.
func (m *ServiceMetrics) conflict(uid types.UID) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, counted := m.conflicting[uid]; counted {
		return
	}

	m.conflicting[uid] = struct{}{}
	m.conflicts.Inc()
}

// resolve stops counting the service with uid as waiting on a write
// conflict; the caller holds mu.
func (m *ServiceMetrics) resolve(uid types.UID) {
	if _, counted := m.conflicting[uid]; !counted {
		return
	}

	delete(m.conflicting, uid)
	m.conflicts.Dec()
}

func (m *ServiceMetrics) add(state serviceState, sign float64) {
	for gauge, set := range map[prometheus.Gauge]bool{m.missing: state.missing, m.pending: state.pending, m.failed: state.failed} {
		if set {
			gauge.Add(sign)
		}
	}

	m.dropped.Add(sign * float64(state.dropped))
}

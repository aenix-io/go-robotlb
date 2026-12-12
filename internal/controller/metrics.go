package controller

import (
	"sync"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// ServiceMetrics are the gauges of the services the controller serves, as
// their last successful reconcile in this process left them, until a
// release of them gets through its Hetzner calls.
type ServiceMetrics struct {
	balancers, missing, dropped, pending, failed prometheus.Gauge

	mu       sync.Mutex
	services map[types.UID]serviceState
}

// serviceState is what a service adds to the gauges besides its balancer.
type serviceState struct {
	missing, pending, failed bool
	dropped                  int
}

// gaugeScope ends the help of each service gauge with when a service
// counts in it.
const gaugeScope = " A successful reconcile in this process sets what a service adds here, and a release of it that gets through its Hetzner Cloud calls removes it."

// NewServiceMetrics registers the service gauges in registry, or takes the
// ones another reconciler of the process registered there; each adds its
// own services to them.
func NewServiceMetrics(registry prometheus.Registerer) *ServiceMetrics {
	return &ServiceMetrics{
		balancers: gauge(registry, "robotlb_balancers_managed", "Services that have a load balancer."+gaugeScope),
		missing:   gauge(registry, "robotlb_services_targets_missing", "Services whose load balancer refused some of their targets."+gaugeScope),
		dropped:   gauge(registry, "robotlb_targets_dropped", "Wanted IP targets the limit of the balancer type left out, summed over the services."+gaugeScope),
		pending:   gauge(registry, "robotlb_certificates_pending", "Services whose managed certificate is not issued yet and that do not count as failed."+gaugeScope),
		failed:    gauge(registry, "robotlb_certificates_failed", "Services whose managed certificate a successful reconcile found failed or refused, until it is issued or the domains change; a restart, a change of leader or a completed release forgets the failure."+gaugeScope),
		services:  map[types.UID]serviceState{},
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

func (m *ServiceMetrics) forget(uid types.UID) {
	if m == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	old, known := m.services[uid]
	if !known {
		return
	}

	delete(m.services, uid)
	m.balancers.Dec()
	m.add(old, -1)
}

func (m *ServiceMetrics) add(state serviceState, sign float64) {
	for gauge, set := range map[prometheus.Gauge]bool{m.missing: state.missing, m.pending: state.pending, m.failed: state.failed} {
		if set {
			gauge.Add(sign)
		}
	}

	m.dropped.Add(sign * float64(state.dropped))
}

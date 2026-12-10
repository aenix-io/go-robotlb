package controller

import (
	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
)

// ServiceMetrics are the gauges of the services the controller serves.
type ServiceMetrics struct {
	balancers, missing, dropped, pending, failed prometheus.Gauge
}

// NewServiceMetrics registers the service gauges in registry, or takes the
// ones another reconciler of the process registered there.
func NewServiceMetrics(registry prometheus.Registerer) *ServiceMetrics {
	return &ServiceMetrics{
		balancers: gauge(registry, "robotlb_balancers_managed", "Services that have a load balancer."),
		missing:   gauge(registry, "robotlb_services_targets_missing", "Services whose load balancer refused some of their targets."),
		dropped:   gauge(registry, "robotlb_targets_dropped", "Planned targets the limit of the balancer type left out, summed over the services."),
		pending:   gauge(registry, "robotlb_certificates_pending", "Services whose managed certificate is not issued yet."),
		failed:    gauge(registry, "robotlb_certificates_failed", "Services whose managed certificate cannot be issued."),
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

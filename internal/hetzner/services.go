package hetzner

import (
	"context"
	"strconv"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// convergeServices deletes the balancer services on unwanted ports,
// updates those on wanted ports that differ, and adds the missing ones. A
// service on a wanted port is never deleted and added again.
func (c *Client) convergeServices(ctx context.Context, balancer *hcloud.LoadBalancer, services []Service) error {
	wanted := make(map[int]*Service, len(services))
	for i := range services {
		wanted[services[i].ListenPort] = &services[i]
	}

	present := map[int]bool{}

	for i := range balancer.Services {
		existing := &balancer.Services[i]
		svc, ok := wanted[existing.ListenPort]
		present[existing.ListenPort] = true

		var err error

		switch {
		case !ok:
			err = c.deleteService(ctx, balancer, existing.ListenPort)
		case !matches(existing, svc):
			err = c.updateService(ctx, balancer, svc)
		}

		if err != nil {
			return err
		}
	}

	for i := range services {
		if present[services[i].ListenPort] {
			continue
		}

		err := c.addService(ctx, balancer, &services[i])
		if err != nil {
			return err
		}
	}

	return nil
}

// check rejects a spec that could never converge: a balancer without a
// public interface and without a network would have no interface at all,
// and of two services on one listen port the second would fail to be
// added on every reconcile.
func check(spec *Spec) error {
	if !spec.PublicInterface && spec.Network == "" {
		return errors.Errorf("load balancer %q has no public interface, so it needs a network", spec.Name)
	}

	seen := make(map[int]bool, len(spec.Services))
	for i := range spec.Services {
		port := spec.Services[i].ListenPort
		if seen[port] {
			return errors.Errorf("two services listen on port %d", port)
		}

		seen[port] = true
	}

	return nil
}

func matches(existing *hcloud.LoadBalancerService, svc *Service) bool {
	check, want := existing.HealthCheck, svc.HealthCheck

	same := existing.Protocol == hcloud.LoadBalancerServiceProtocolTCP &&
		existing.DestinationPort == svc.DestinationPort &&
		existing.Proxyprotocol == svc.ProxyProtocol &&
		check.Protocol == hcloud.LoadBalancerServiceProtocol(want.Protocol) &&
		check.Port == want.Port &&
		check.Interval == want.Interval &&
		check.Timeout == want.Timeout &&
		check.Retries == want.Retries
	if !same || want.Protocol != HealthCheckHTTP {
		return same
	}

	return check.HTTP != nil && check.HTTP.Path == want.Path
}

func listener(balancer *hcloud.LoadBalancer, port int) string {
	return "port " + strconv.Itoa(port) + " of load balancer " + quote(balancer.Name)
}

func (c *Client) deleteService(ctx context.Context, balancer *hcloud.LoadBalancer, port int) error {
	return c.act(ctx, "delete the service on "+listener(balancer, port), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.DeleteService(ctx, balancer, port)
	})
}

func (c *Client) updateService(ctx context.Context, balancer *hcloud.LoadBalancer, svc *Service) error {
	check := svc.HealthCheck
	opts := hcloud.LoadBalancerUpdateServiceOpts{
		Protocol:        hcloud.LoadBalancerServiceProtocolTCP,
		DestinationPort: new(svc.DestinationPort),
		Proxyprotocol:   new(svc.ProxyProtocol),
		HealthCheck: &hcloud.LoadBalancerUpdateServiceOptsHealthCheck{
			Protocol: hcloud.LoadBalancerServiceProtocol(check.Protocol),
			Port:     new(check.Port),
			Interval: new(check.Interval),
			Timeout:  new(check.Timeout),
			Retries:  new(check.Retries),
		},
	}

	if check.Protocol == HealthCheckHTTP {
		opts.HealthCheck.HTTP = &hcloud.LoadBalancerUpdateServiceOptsHealthCheckHTTP{Path: new(check.Path)}
	}

	return c.act(ctx, "update the service on "+listener(balancer, svc.ListenPort), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.UpdateService(ctx, balancer, svc.ListenPort, opts)
	})
}

func (c *Client) addService(ctx context.Context, balancer *hcloud.LoadBalancer, svc *Service) error {
	check := svc.HealthCheck
	opts := hcloud.LoadBalancerAddServiceOpts{
		Protocol:        hcloud.LoadBalancerServiceProtocolTCP,
		ListenPort:      new(svc.ListenPort),
		DestinationPort: new(svc.DestinationPort),
		Proxyprotocol:   new(svc.ProxyProtocol),
		HealthCheck: &hcloud.LoadBalancerAddServiceOptsHealthCheck{
			Protocol: hcloud.LoadBalancerServiceProtocol(check.Protocol),
			Port:     new(check.Port),
			Interval: new(check.Interval),
			Timeout:  new(check.Timeout),
			Retries:  new(check.Retries),
		},
	}

	if check.Protocol == HealthCheckHTTP {
		opts.HealthCheck.HTTP = &hcloud.LoadBalancerAddServiceOptsHealthCheckHTTP{Path: new(check.Path)}
	}

	return c.act(ctx, "add a service on "+listener(balancer, svc.ListenPort), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.AddService(ctx, balancer, opts)
	})
}

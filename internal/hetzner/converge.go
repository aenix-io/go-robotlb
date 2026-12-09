package hetzner

import (
	"context"
	"net"
	"slices"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// converge brings the algorithm, type, network, services and targets of
// balancer to spec, in that order, and reports whether targets are missing.
func (c *Client) converge(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec) (bool, error) {
	limit, err := c.MaxTargets(ctx, spec.Type)
	if err != nil {
		return false, err
	}

	planned := plan(spec.Targets, limit)

	err = c.convergeAlgorithm(ctx, balancer, spec.Algorithm)
	if err != nil {
		return false, err
	}

	err = c.convergeType(ctx, balancer, spec.Type, planned, limit)
	if err != nil {
		return false, err
	}

	err = c.convergeNetwork(ctx, balancer, spec)
	if err != nil {
		return false, err
	}

	err = c.convergeServices(ctx, balancer, spec.Services)
	if err != nil {
		return false, err
	}

	return c.convergeTargets(ctx, balancer, planned)
}

// plan returns the canonical forms of ips sorted as strings, without
// duplicates, at most limit of them; sorting before the cut keeps the
// chosen set the same from one reconcile to the next.
func plan(ips []string, limit int) []string {
	planned := make([]string, 0, len(ips))
	for _, ip := range ips {
		planned = append(planned, canonical(ip))
	}

	slices.Sort(planned)
	planned = slices.Compact(planned)

	return planned[:min(len(planned), max(0, limit))]
}

func (c *Client) convergeAlgorithm(ctx context.Context, balancer *hcloud.LoadBalancer, algorithm Algorithm) error {
	wanted := algorithmType(algorithm)
	if balancer.Algorithm.Type == wanted {
		return nil
	}

	return c.act(ctx, "change the algorithm of load balancer "+quote(balancer.Name), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.ChangeAlgorithm(ctx, balancer, hcloud.LoadBalancerChangeAlgorithmOpts{Type: wanted})
	})
}

// convergeType changes the type. Hetzner refuses a type that holds fewer
// targets than the balancer has, so for such a type the IP targets that
// are not planned go first.
func (c *Client) convergeType(ctx context.Context, balancer *hcloud.LoadBalancer, lbType string, planned []string, limit int) error {
	if balancer.LoadBalancerType != nil && balancer.LoadBalancerType.Name == lbType {
		return nil
	}

	if limit < len(balancer.Targets) {
		err := c.removeUnplanned(ctx, balancer, planned)
		if err != nil {
			return err
		}
	}

	return c.act(ctx, "change the type of load balancer "+quote(balancer.Name)+" to "+lbType, func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.ChangeType(ctx, balancer, hcloud.LoadBalancerChangeTypeOpts{
			LoadBalancerType: &hcloud.LoadBalancerType{Name: lbType},
		})
	})
}

// convergeNetwork keeps the attachment to the wanted network when its
// address is the requested one, or any address when none is requested,
// detaches every other one, and then attaches the wanted network.
func (c *Client) convergeNetwork(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec) error {
	var (
		wanted  *hcloud.Network
		address net.IP
		err     error
	)

	if spec.Network != "" {
		wanted, address, err = c.wantedNetwork(ctx, spec.Network, spec.PrivateIP)
		if err != nil {
			return err
		}
	}

	attached := false

	for _, private := range balancer.PrivateNet {
		if wanted != nil && private.Network.ID == wanted.ID && (address == nil || private.IP.Equal(address)) {
			attached = true

			continue
		}

		err := c.act(ctx, "detach load balancer "+quote(balancer.Name)+" from a network", func() (*hcloud.Action, *hcloud.Response, error) {
			return c.api.LoadBalancer.DetachFromNetwork(ctx, balancer, hcloud.LoadBalancerDetachFromNetworkOpts{Network: private.Network})
		})
		if err != nil {
			return err
		}
	}

	if wanted == nil || attached {
		return nil
	}

	return c.act(ctx, "attach load balancer "+quote(balancer.Name)+" to network "+quote(wanted.Name), func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.AttachToNetwork(ctx, balancer, hcloud.LoadBalancerAttachToNetworkOpts{Network: wanted, IP: address})
	})
}

func (c *Client) wantedNetwork(ctx context.Context, name, privateIP string) (*hcloud.Network, net.IP, error) {
	var address net.IP

	if privateIP != "" {
		// An address that does not parse would never match the attached
		// one and detach the balancer on every reconcile.
		address = net.ParseIP(privateIP)
		if address == nil {
			return nil, nil, errors.Errorf("private IP %q is not an IP address", privateIP)
		}
	}

	networks, err := fetch(ctx, c, "look up network "+quote(name), func() ([]*hcloud.Network, *hcloud.Response, error) {
		return c.api.Network.List(ctx, hcloud.NetworkListOpts{Name: name, PerPage: perPage})
	})
	if err != nil {
		return nil, nil, err
	}

	switch len(networks) {
	case 0:
		return nil, nil, errors.Errorf("network %q does not exist", name)
	case 1:
		return networks[0], address, nil
	default:
		return nil, nil, errors.Errorf("%d networks are named %q", len(networks), name)
	}
}

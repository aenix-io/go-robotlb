package hetzner

import (
	"context"
	"net"
	"slices"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// convergeTargets removes the IP targets that are not planned and adds the
// planned ones that are missing; server and label selector targets are
// left alone. A target Hetzner rejects for good is logged and skipped. It
// reports whether fewer targets than planned are present, and fails when
// none of a non-empty plan is.
func (c *Client) convergeTargets(ctx context.Context, balancer *hcloud.LoadBalancer, planned []string) (bool, error) {
	err := c.removeUnplanned(ctx, balancer, planned)
	if err != nil {
		return false, err
	}

	present := map[string]bool{}

	for _, target := range balancer.Targets {
		if target.Type == hcloud.LoadBalancerTargetTypeIP && target.IP != nil {
			present[canonical(target.IP.IP)] = true
		}
	}

	count := 0

	for _, address := range planned {
		if present[address] {
			count++

			continue
		}

		err := c.act(ctx, "add target "+address+" to load balancer "+quote(balancer.Name), func() (*hcloud.Action, *hcloud.Response, error) {
			return c.api.LoadBalancer.AddIPTarget(ctx, balancer, hcloud.LoadBalancerAddIPTargetOpts{IP: net.ParseIP(address)})
		})

		switch {
		case err == nil, hcloud.IsError(err, hcloud.ErrorCodeTargetAlreadyDefined):
			count++
		case rejected(err):
			c.logger.WarnContext(ctx, "load balancer target rejected",
				"load_balancer", balancer.Name, "ip", address, "error", err)
		default:
			return false, err
		}
	}

	if count == 0 && len(planned) > 0 {
		return false, errors.Errorf("load balancer %q accepted none of its %d targets", balancer.Name, len(planned))
	}

	return count < len(planned), nil
}

// removeUnplanned removes the IP targets of balancer that are not in
// planned, and drops them from balancer.Targets.
func (c *Client) removeUnplanned(ctx context.Context, balancer *hcloud.LoadBalancer, planned []string) error {
	for i := 0; i < len(balancer.Targets); {
		target := balancer.Targets[i]
		if target.Type != hcloud.LoadBalancerTargetTypeIP || target.IP == nil || slices.Contains(planned, canonical(target.IP.IP)) {
			i++

			continue
		}

		err := c.act(ctx, "remove target "+target.IP.IP+" from load balancer "+quote(balancer.Name), func() (*hcloud.Action, *hcloud.Response, error) {
			return c.api.LoadBalancer.RemoveIPTarget(ctx, balancer, net.ParseIP(target.IP.IP))
		})
		if err != nil {
			return err
		}

		balancer.Targets = slices.Delete(balancer.Targets, i, i+1)
	}

	return nil
}

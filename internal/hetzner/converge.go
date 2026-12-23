package hetzner

import (
	"context"
	"net"
	"slices"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// converge brings the algorithm, type, network with its public interface,
// managed certificate, services, targets and reverse DNS of balancer to
// spec, in that order, records in result what the steps report, and then
// deletes the service's managed certificates that are left over.
func (c *Client) converge(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec, found *found, result *Result) error {
	result.PrimaryIPsNotApplied = notApplied(balancer, spec, found)

	lbType, err := c.typeNamed(ctx, spec.Type)
	if err != nil {
		return err
	}

	services, dropped := fit(spec.Services, lbType.MaxServices)
	result.ServicesDropped, result.MaxServices = dropped, lbType.MaxServices

	// Server and label selector targets take places in the type's limit too.
	var planned []string

	planned, result.TargetsDropped = plan(spec.Targets, lbType.MaxTargets-foreignTargets(balancer))

	err = c.convergeAlgorithm(ctx, balancer, spec.Algorithm)
	if err != nil {
		return err
	}

	err = c.convergeType(ctx, balancer, lbType, planned, services)
	if err != nil {
		return err
	}

	err = c.convergeInterfaces(ctx, balancer, spec.PublicInterface, found.network, found.address)
	if err != nil {
		return err
	}

	managed, err := c.convergeManagedCertificate(ctx, balancer, spec, found, result)
	if err != nil {
		return err
	}

	err = c.convergeServices(ctx, balancer, services, lbType.MaxServices, certificatesOf(found.certificates, managed))
	if err != nil {
		return err
	}

	result.TargetsRefused, err = c.convergeTargets(ctx, balancer, planned)
	if err != nil {
		return err
	}

	err = c.convergeReverseDNS(ctx, balancer, spec)
	if err != nil {
		return err
	}

	result.CertificatesInUse, err = c.deleteLeftovers(ctx, balancer, spec, found.managed)

	return err
}

// notApplied returns the Primary IPs of spec, as it names them, that
// balancer does not have, those that do not exist included. A balancer
// takes Primary IPs only when it is created.
func notApplied(balancer *hcloud.LoadBalancer, spec *Spec, found *found) []string {
	var missing []string

	for _, want := range []struct {
		ref     string
		primary *hcloud.PrimaryIP
		have    int64
	}{{spec.PrimaryIPv4, found.primaryIPv4, balancer.PublicNet.IPv4.ID}, {spec.PrimaryIPv6, found.primaryIPv6, balancer.PublicNet.IPv6.ID}} {
		if want.ref != "" && (want.primary == nil || want.primary.ID != want.have) {
			missing = append(missing, want.ref)
		}
	}

	return missing
}

// convergeReverseDNS sets the reverse DNS of each public address that has
// a wanted name it does not carry.
func (c *Client) convergeReverseDNS(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec) error {
	if !balancer.PublicNet.Enabled {
		return nil
	}

	for _, address := range []struct {
		ip        net.IP
		have, ptr string
	}{
		{balancer.PublicNet.IPv4.IP, balancer.PublicNet.IPv4.DNSPtr, spec.IPv4RDNS},
		{balancer.PublicNet.IPv6.IP, balancer.PublicNet.IPv6.DNSPtr, spec.IPv6RDNS},
	} {
		if address.ptr == "" || address.ip == nil || address.have == address.ptr {
			continue
		}

		err := c.act(ctx, "set the reverse DNS of "+address.ip.String()+" of load balancer "+quote(balancer.Name), func() (*hcloud.Action, *hcloud.Response, error) {
			return c.api.LoadBalancer.ChangeDNSPtr(ctx, balancer, address.ip.String(), new(address.ptr))
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// plan returns the canonical forms of ips sorted as strings, without
// duplicates, at most limit of them, and how many the limit left out;
// sorting before the cut keeps the chosen set the same from one reconcile
// to the next.
func plan(ips []string, limit int) ([]string, int) {
	planned := make([]string, 0, len(ips))
	for _, ip := range ips {
		planned = append(planned, canonical(ip))
	}

	slices.Sort(planned)
	planned = slices.Compact(planned)
	kept := min(len(planned), max(0, limit))

	return planned[:kept], len(planned) - kept
}

func foreignTargets(balancer *hcloud.LoadBalancer) int {
	count := 0

	for _, target := range balancer.Targets {
		if target.Type != hcloud.LoadBalancerTargetTypeIP {
			count++
		}
	}

	return count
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
// targets or services than the balancer has, so for such a type the IP
// targets that are not planned and the services that have no place go
// first.
func (c *Client) convergeType(ctx context.Context, balancer *hcloud.LoadBalancer, lbType *hcloud.LoadBalancerType, planned []string, services []Service) error {
	if balancer.LoadBalancerType != nil && balancer.LoadBalancerType.Name == lbType.Name {
		return nil
	}

	if lbType.MaxTargets < len(balancer.Targets) {
		err := c.removeUnplanned(ctx, balancer, planned)
		if err != nil {
			return err
		}
	}

	err := c.shrinkServices(ctx, balancer, services, lbType.MaxServices)
	if err != nil {
		return err
	}

	return c.act(ctx, "change the type of load balancer "+quote(balancer.Name)+" to "+lbType.Name, func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.ChangeType(ctx, balancer, hcloud.LoadBalancerChangeTypeOpts{
			LoadBalancerType: &hcloud.LoadBalancerType{Name: lbType.Name},
		})
	})
}

// convergeInterfaces brings the public interface and the network
// attachments to what is wanted without ever leaving the balancer with
// neither: the public interface comes on before the last network goes,
// and goes off once a network is attached, also after a failed network
// step, so that a private balancer does not stay public.
func (c *Client) convergeInterfaces(ctx context.Context, balancer *hcloud.LoadBalancer, public bool, network *hcloud.Network, address net.IP) error {
	if public && !balancer.PublicNet.Enabled {
		err := c.setPublicInterface(ctx, balancer, true)
		if err != nil {
			return err
		}
	}

	err := c.convergeNetwork(ctx, balancer, public, network, address)

	if !public && balancer.PublicNet.Enabled && len(balancer.PrivateNet) > 0 {
		offErr := c.setPublicInterface(ctx, balancer, false)
		if err == nil {
			err = offErr
		}
	}

	return err
}

func (c *Client) setPublicInterface(ctx context.Context, balancer *hcloud.LoadBalancer, enabled bool) error {
	what, change := "disable", c.api.LoadBalancer.DisablePublicInterface
	if enabled {
		what, change = "enable", c.api.LoadBalancer.EnablePublicInterface
	}

	err := c.act(ctx, what+" the public interface of load balancer "+quote(balancer.Name), func() (*hcloud.Action, *hcloud.Response, error) {
		return change(ctx, balancer)
	})
	if err != nil {
		return err
	}

	balancer.PublicNet.Enabled = enabled

	return nil
}

// convergeNetwork keeps the attachment to the wanted network when its
// address is the requested one, or any address when none is requested,
// detaches every other one, and attaches the wanted network.
//
// The wanted network is attached before the others go, so that a private
// balancer keeps an interface without its public one. That is impossible
// in a network the balancer is still in, and Hetzner may hold a balancer
// in one network only; then the others go first. When that attach fails,
// a private balancer goes back to the network it left.
func (c *Client) convergeNetwork(ctx context.Context, balancer *hcloud.LoadBalancer, public bool, wanted *hcloud.Network, address net.IP) error {
	attached, stale := attachments(balancer, wanted, address)

	inWanted := slices.ContainsFunc(stale, func(p hcloud.LoadBalancerPrivateNet) bool { return wanted != nil && p.Network.ID == wanted.ID })
	if !attached && !inWanted {
		err := c.attach(ctx, balancer, wanted, address)
		if err != nil && !hcloud.IsError(err, hcloud.ErrorCodeLoadBalancerAlreadyAttached) {
			return err
		}

		attached = err == nil
	}

	for _, private := range stale {
		err := c.detach(ctx, balancer, private.Network)
		if err != nil {
			return err
		}
	}

	if attached {
		return nil
	}

	err := c.attach(ctx, balancer, wanted, address)
	if err != nil && !public && len(balancer.PrivateNet) == 0 && len(stale) > 0 {
		// Best effort: the attach error is the one to report.
		back := stale[len(stale)-1]
		_ = c.attach(ctx, balancer, back.Network, back.IP)
	}

	return err
}

// attachments reports whether balancer is in the wanted network at the
// wanted address, any when none is wanted, and returns every other
// attachment. With no wanted network the balancer counts as attached.
func attachments(balancer *hcloud.LoadBalancer, wanted *hcloud.Network, address net.IP) (bool, []hcloud.LoadBalancerPrivateNet) {
	attached := wanted == nil

	var stale []hcloud.LoadBalancerPrivateNet

	for _, private := range balancer.PrivateNet {
		if wanted != nil && private.Network.ID == wanted.ID && (address == nil || private.IP.Equal(address)) {
			attached = true
		} else {
			stale = append(stale, private)
		}
	}

	return attached, stale
}

func (c *Client) attach(ctx context.Context, balancer *hcloud.LoadBalancer, network *hcloud.Network, address net.IP) error {
	name := "a network"
	if network.Name != "" {
		name = "network " + quote(network.Name)
	}

	err := c.act(ctx, "attach load balancer "+quote(balancer.Name)+" to "+name, func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.AttachToNetwork(ctx, balancer, hcloud.LoadBalancerAttachToNetworkOpts{Network: network, IP: address})
	})
	if err != nil {
		return err
	}

	return c.refreshPrivateNet(ctx, balancer, network, address)
}

// detach detaches balancer from network, turning the public interface on
// first when network is the balancer's last interface.
func (c *Client) detach(ctx context.Context, balancer *hcloud.LoadBalancer, network *hcloud.Network) error {
	if len(balancer.PrivateNet) == 1 && !balancer.PublicNet.Enabled {
		err := c.setPublicInterface(ctx, balancer, true)
		if err != nil {
			return err
		}
	}

	err := c.act(ctx, "detach load balancer "+quote(balancer.Name)+" from a network", func() (*hcloud.Action, *hcloud.Response, error) {
		return c.api.LoadBalancer.DetachFromNetwork(ctx, balancer, hcloud.LoadBalancerDetachFromNetworkOpts{Network: network})
	})
	if err != nil {
		return err
	}

	balancer.PrivateNet = slices.DeleteFunc(balancer.PrivateNet, func(p hcloud.LoadBalancerPrivateNet) bool {
		return p.Network.ID == network.ID
	})

	return nil
}

// refreshPrivateNet records the new attachment to network; when Hetzner
// picked the address, the attachments are read back.
func (c *Client) refreshPrivateNet(ctx context.Context, balancer *hcloud.LoadBalancer, network *hcloud.Network, address net.IP) error {
	if address != nil {
		balancer.PrivateNet = append(balancer.PrivateNet, hcloud.LoadBalancerPrivateNet{Network: network, IP: address})

		return nil
	}

	fresh, err := fetch(ctx, c, "look up load balancer "+quote(balancer.Name), func() (*hcloud.LoadBalancer, *hcloud.Response, error) {
		return c.api.LoadBalancer.GetByID(ctx, balancer.ID)
	})
	if err != nil {
		return err
	}

	if fresh != nil {
		balancer.PrivateNet = fresh.PrivateNet
	}

	return nil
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
		if address != nil && networks[0].IPRange != nil && !networks[0].IPRange.Contains(address) {
			return nil, nil, errors.Errorf("private IP %q is outside network %q", privateIP, name)
		}

		return networks[0], address, nil
	default:
		return nil, nil, errors.Errorf("%d networks are named %q", len(networks), name)
	}
}

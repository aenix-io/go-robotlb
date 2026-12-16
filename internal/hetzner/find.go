package hetzner

import (
	"context"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

type verdict int

const (
	use verdict = iota
	adopt
	skip
)

// fallbackLocation takes a new balancer that nothing else places.
const fallbackLocation = "hel1"

// obtain returns the balancer labelled with the service UID, else adopts
// an unlabelled one under the legacy name or the name, else creates one.
func (c *Client) obtain(ctx context.Context, spec *Spec, found *found) (*hcloud.LoadBalancer, error) {
	balancer, ok, err := c.find(ctx, spec)
	if err != nil || ok {
		return balancer, err
	}

	return c.create(ctx, spec, found)
}

// find returns the balancer labelled with the service UID, else adopts an
// unlabelled one under the legacy name or the name; ok is false when there
// is neither. The lookup by name and the adoption hold the adoption token,
// so a service that reconciles at the same time reads the label an
// adoption wrote. The label lookup needs no token: it matches only the
// service's own UID, which no other service writes.
func (c *Client) find(ctx context.Context, spec *Spec) (*hcloud.LoadBalancer, bool, error) {
	labelled, err := c.owned(ctx, spec.ServiceUID)
	if err != nil {
		return nil, false, err
	}

	switch len(labelled) {
	case 0:
	case 1:
		return labelled[0], true, nil
	default:
		return nil, false, errors.Errorf("%d load balancers are labelled %s=%s", len(labelled), OwnerLabel, spec.ServiceUID)
	}

	select {
	case c.adoption <- struct{}{}:
	case <-ctx.Done():
		return nil, false, errors.Wrap(ctx.Err(), "failed to wait for another service's balancer lookup")
	}

	defer func() { <-c.adoption }()

	names := []string{spec.Name}
	if spec.LegacyName != "" {
		names = []string{spec.LegacyName, spec.Name}
	}

	for i, name := range names {
		balancer, verdict, err := c.recogniseNamed(ctx, name, spec, i < len(names)-1)
		if err != nil {
			return nil, false, err
		}

		switch verdict {
		case use:
			return balancer, true, nil
		case adopt:
			adopted, err := c.adopt(ctx, balancer, spec.ServiceUID)

			return adopted, err == nil, err
		case skip:
		}
	}

	return nil, false, nil
}

func (c *Client) owned(ctx context.Context, serviceUID string) ([]*hcloud.LoadBalancer, error) {
	selector := OwnerLabel + "=" + serviceUID

	return fetch(ctx, c, "list the load balancers labelled "+selector, func() ([]*hcloud.LoadBalancer, *hcloud.Response, error) {
		balancers, err := c.api.LoadBalancer.AllWithOpts(ctx, hcloud.LoadBalancerListOpts{LabelSelector: selector})

		return balancers, nil, errors.WithStack(err)
	})
}

// recogniseNamed looks the balancer called name up and decides what to do
// with it; skip when there is none.
func (c *Client) recogniseNamed(ctx context.Context, name string, spec *Spec, legacy bool) (*hcloud.LoadBalancer, verdict, error) {
	balancers, err := fetch(ctx, c, "look up load balancer "+quote(name), func() ([]*hcloud.LoadBalancer, *hcloud.Response, error) {
		return c.api.LoadBalancer.List(ctx, hcloud.LoadBalancerListOpts{Name: name, PerPage: perPage})
	})
	if err != nil {
		return nil, skip, err
	}

	// The API lists every balancer for an empty name filter.
	balancers = slices.DeleteFunc(balancers, func(b *hcloud.LoadBalancer) bool { return b.Name != name })

	switch len(balancers) {
	case 0:
		return nil, skip, nil
	case 1:
		verdict, err := recognise(balancers[0], spec, legacy)

		return balancers[0], verdict, err
	default:
		return nil, skip, errors.Errorf("%d load balancers are named %q", len(balancers), name)
	}
}

// recognise decides whether a balancer found by name is the service's.
// Under the legacy name a balancer that is not is skipped; under the name
// it is an error, since creating one would fail on the taken name.
func recognise(balancer *hcloud.LoadBalancer, spec *Spec, legacy bool) (verdict, error) {
	owner, labelled := balancer.Labels[OwnerLabel]

	switch {
	case labelled && owner == spec.ServiceUID:
		return use, nil
	case labelled && legacy:
		return skip, nil
	case labelled:
		return skip, NewForeignBalancerError(balancer.Name, owner)
	}

	if onlyIPTargets(balancer) {
		// Never skipped: that would create a second balancer with a new
		// address while the service only waits for its nodes.
		if len(spec.Targets) == 0 {
			return skip, errors.Wrapf(ErrBalancerUnrecognisableWithoutNodes, "load balancer %q", balancer.Name)
		}

		if targetsAnyOf(balancer, spec.Targets) {
			return adopt, nil
		}
	}

	if legacy {
		return skip, nil
	}

	return skip, errors.Wrapf(ErrUnrecognisedBalancer, "load balancer %q", balancer.Name)
}

func onlyIPTargets(balancer *hcloud.LoadBalancer) bool {
	for _, target := range balancer.Targets {
		if target.Type != hcloud.LoadBalancerTargetTypeIP {
			return false
		}
	}

	return true
}

func targetsAnyOf(balancer *hcloud.LoadBalancer, ips []string) bool {
	nodes := map[string]bool{}
	for _, ip := range ips {
		nodes[canonical(ip)] = true
	}

	for _, target := range balancer.Targets {
		if target.IP != nil && nodes[canonical(target.IP.IP)] {
			return true
		}
	}

	return false
}

// canonical returns ip in the form Hetzner reports it, or as is when it
// does not parse.
func canonical(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return ip
	}

	return parsed.String()
}

func (c *Client) adopt(ctx context.Context, balancer *hcloud.LoadBalancer, serviceUID string) (*hcloud.LoadBalancer, error) {
	labels := maps.Clone(balancer.Labels)
	if labels == nil {
		labels = map[string]string{}
	}

	labels[OwnerLabel] = serviceUID

	return fetch(ctx, c, "label load balancer "+quote(balancer.Name), func() (*hcloud.LoadBalancer, *hcloud.Response, error) {
		return c.api.LoadBalancer.Update(ctx, balancer, hcloud.LoadBalancerUpdateOpts{Labels: labels})
	})
}

// create creates the balancer in its location, else in its network zone,
// at the location of its Primary IPs when it has them, which the API
// requires them to share, else in that location, else in the network
// zone of its network when every subnet is in one, else in
// fallbackLocation.
func (c *Client) create(ctx context.Context, spec *Spec, found *found) (*hcloud.LoadBalancer, error) {
	location, err := usablePrimaryIPs(spec, found)
	if err != nil {
		return nil, err
	}

	what := "create load balancer " + quote(spec.Name)
	opts := hcloud.LoadBalancerCreateOpts{
		Name:             spec.Name,
		LoadBalancerType: &hcloud.LoadBalancerType{Name: spec.Type},
		Algorithm:        &hcloud.LoadBalancerAlgorithm{Type: algorithmType(spec.Algorithm)},
		Labels:           map[string]string{OwnerLabel: spec.ServiceUID},
		PublicInterface:  new(spec.PublicInterface),
	}

	err = c.place(ctx, spec, found, location, &opts)
	if err != nil {
		return nil, err
	}

	if found.primaryIPv4 != nil || found.primaryIPv6 != nil {
		opts.PublicNet = &hcloud.LoadBalancerCreateOptsPublicNet{IPv4: found.primaryIPv4, IPv6: found.primaryIPv6}
	}

	// Without a public interface the balancer needs its network from the
	// start; the network step attaches it otherwise.
	if !spec.PublicInterface {
		opts.Network = found.network
	}

	created, err := fetch(ctx, c, what, func() (hcloud.LoadBalancerCreateResult, *hcloud.Response, error) {
		return c.api.LoadBalancer.Create(ctx, opts)
	})
	if err != nil {
		return nil, err
	}

	err = c.wait(ctx, what, created.Action)
	if err != nil {
		return nil, err
	}

	return created.LoadBalancer, nil
}

// place sets where opts create the balancer: location, else the network
// zone of spec, else the zone of its network, else fallbackLocation. A
// balancer that joins a network is refused in a zone where the network
// has no subnet, since it could not join it there.
func (c *Client) place(ctx context.Context, spec *Spec, found *found, location string, opts *hcloud.LoadBalancerCreateOpts) error {
	switch {
	case location != "":
		opts.Location = &hcloud.Location{Name: location}
	case spec.NetworkZone != "":
		opts.NetworkZone = hcloud.NetworkZone(spec.NetworkZone)
	case networkZone(found.network) != "":
		opts.NetworkZone = networkZone(found.network)
	default:
		opts.Location = &hcloud.Location{Name: fallbackLocation}
	}

	if found.network == nil {
		return nil
	}

	zone := opts.NetworkZone
	if opts.Location != nil {
		var err error

		zone, err = c.zoneOf(ctx, opts.Location.Name)
		if err != nil {
			return err
		}
	}

	if hasSubnetIn(found.network, zone) {
		return nil
	}

	zones := subnetZones(found.network)
	if len(zones) == 0 {
		return errors.Errorf("network %q has no subnet, so a new load balancer cannot join it; add a subnet and set robotlb/lb-location to a location in its zone", spec.Network)
	}

	return errors.Errorf("a new load balancer would go to network zone %q, where network %q has no subnet; its subnets are in %s, so set robotlb/lb-location to a location there",
		zone, spec.Network, strings.Join(zones, ", "))
}

// zoneOf looks up the network zone of the location called name.
func (c *Client) zoneOf(ctx context.Context, name string) (hcloud.NetworkZone, error) {
	location, err := fetch(ctx, c, "look up location "+quote(name), func() (*hcloud.Location, *hcloud.Response, error) {
		return c.api.Location.GetByName(ctx, name)
	})
	if err != nil {
		return "", err
	}

	if location == nil {
		return "", errors.Errorf("location %q does not exist", name)
	}

	return location.NetworkZone, nil
}

func algorithmType(algorithm Algorithm) hcloud.LoadBalancerAlgorithmType {
	return hcloud.LoadBalancerAlgorithmType(strings.ReplaceAll(string(algorithm), "-", "_"))
}

// summary describes balancer, with its public addresses only while its
// public interface is on, and its address in network when it is attached
// to it.
func summary(balancer *hcloud.LoadBalancer, network *hcloud.Network) Balancer {
	result := Balancer{ID: balancer.ID, Name: balancer.Name}

	if balancer.PublicNet.Enabled {
		result.IPv4 = ipString(balancer.PublicNet.IPv4.IP)
		result.IPv6 = ipString(balancer.PublicNet.IPv6.IP)
	}

	for _, private := range balancer.PrivateNet {
		if network != nil && private.Network != nil && private.Network.ID == network.ID {
			result.PrivateIP = ipString(private.IP)
		}
	}

	return result
}

// addresses lists every address of balancers: the public ones and the
// private one in each network.
func addresses(balancers []*hcloud.LoadBalancer) []string {
	var all []string

	for _, balancer := range balancers {
		all = append(all, ipString(balancer.PublicNet.IPv4.IP), ipString(balancer.PublicNet.IPv6.IP))

		for _, private := range balancer.PrivateNet {
			all = append(all, ipString(private.IP))
		}
	}

	return slices.DeleteFunc(all, func(address string) bool { return address == "" })
}

func ipString(ip net.IP) string {
	if ip == nil {
		return ""
	}

	return ip.String()
}

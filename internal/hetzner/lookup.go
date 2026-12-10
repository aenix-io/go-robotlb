package hetzner

import (
	"context"
	"net"
	"slices"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// found is what a reconcile looks up before it changes anything: a network
// or private IP that cannot be used, or a certificate that does not exist,
// fails it before a balancer is created, adopted or changed. Whether the
// Primary IPs exist and can be used is checked only before a balancer is
// created.
type found struct {
	network *hcloud.Network
	address net.IP
	// primaryIPv4 and primaryIPv6 are nil unless the spec names them and
	// they exist.
	primaryIPv4 *hcloud.PrimaryIP
	primaryIPv6 *hcloud.PrimaryIP
	// certificates maps each certificate the services name to its ID.
	certificates map[string]int64
	// managed are the managed certificates labelled with the service.
	managed []*hcloud.Certificate
}

func (c *Client) lookUp(ctx context.Context, spec *Spec) (*found, error) {
	result := &found{certificates: map[string]int64{}}

	var err error

	if spec.Network != "" {
		result.network, result.address, err = c.wantedNetwork(ctx, spec.Network, spec.PrivateIP)
		if err != nil {
			return nil, err
		}
	}

	for _, want := range []struct {
		ref string
		to  **hcloud.PrimaryIP
	}{{spec.PrimaryIPv4, &result.primaryIPv4}, {spec.PrimaryIPv6, &result.primaryIPv6}} {
		if want.ref == "" {
			continue
		}

		*want.to, err = c.primaryIP(ctx, want.ref)
		if err != nil {
			return nil, err
		}
	}

	err = c.lookUpCertificates(ctx, spec.Services, result.certificates)
	if err != nil {
		return nil, err
	}

	// Listed whatever the spec asks for: those it no longer asks for are
	// deleted.
	result.managed, err = c.managedCertificates(ctx, spec.ServiceUID)
	if err != nil {
		return nil, err
	}

	return result, nil
}

func (c *Client) primaryIP(ctx context.Context, ref string) (*hcloud.PrimaryIP, error) {
	return fetch(ctx, c, "look up Primary IP "+quote(ref), func() (*hcloud.PrimaryIP, *hcloud.Response, error) {
		return c.api.PrimaryIP.Get(ctx, ref)
	})
}

// lookUpCertificates records in ids the ID of every certificate services
// name, by ID or by name.
func (c *Client) lookUpCertificates(ctx context.Context, services []Service, ids map[string]int64) error {
	for i := range services {
		if services[i].HTTP == nil {
			continue
		}

		for _, ref := range services[i].HTTP.Certificates {
			if _, known := ids[ref]; known {
				continue
			}

			certificate, err := fetch(ctx, c, "look up certificate "+quote(ref), func() (*hcloud.Certificate, *hcloud.Response, error) {
				return c.api.Certificate.Get(ctx, ref)
			})
			if err != nil {
				return err
			}

			if certificate == nil {
				return errors.Errorf("certificate %q does not exist", ref)
			}

			ids[ref] = certificate.ID
		}
	}

	return nil
}

// usablePrimaryIPs refuses the Primary IPs a new balancer in location, or
// in zone when location is empty, or attached to the wanted network could
// not take, those that do not exist included, and returns the location to
// create it in: location, else the one of the Primary IPs, else empty.
func usablePrimaryIPs(spec *Spec, ips *found) (string, error) {
	location := spec.Location

	for _, want := range []struct {
		ref     string
		primary *hcloud.PrimaryIP
		family  hcloud.PrimaryIPType
	}{{spec.PrimaryIPv4, ips.primaryIPv4, hcloud.PrimaryIPTypeIPv4}, {spec.PrimaryIPv6, ips.primaryIPv6, hcloud.PrimaryIPTypeIPv6}} {
		if want.ref == "" {
			continue
		}

		if want.primary == nil {
			return "", errors.Errorf("Primary IP %q does not exist", want.ref)
		}

		problem := primaryIPProblem(spec, ips.network, want.primary, want.family, location)
		if problem != "" {
			return "", errors.Errorf("Primary IP %q %s", want.ref, problem)
		}

		location, _ = placeOf(want.primary)
	}

	return location, nil
}

// primaryIPProblem says why a new balancer in location, or as the spec
// places it when location is empty, could not take primary, or returns ""
// when it could.
func primaryIPProblem(spec *Spec, network *hcloud.Network, primary *hcloud.PrimaryIP, family hcloud.PrimaryIPType, location string) string {
	located, zone := placeOf(primary)

	switch {
	case primary.Type != family:
		return "is not an " + string(family) + " address"
	case primary.Blocked:
		return "is blocked"
	case primary.AssigneeID != 0:
		return "is assigned to another resource"
	case location != "" && located != location:
		return "is in location " + quote(located) + ", not " + quote(location)
	case location == "" && spec.NetworkZone != "" && string(zone) != spec.NetworkZone:
		return "is in network zone " + quote(string(zone)) + ", not " + quote(spec.NetworkZone)
	case network != nil && !hasSubnetIn(network, zone):
		return "is in network zone " + quote(string(zone)) + ", where network " + quote(spec.Network) + " has no subnet"
	}

	return ""
}

func placeOf(primary *hcloud.PrimaryIP) (string, hcloud.NetworkZone) {
	if primary.Location == nil {
		return "", ""
	}

	return primary.Location.Name, primary.Location.NetworkZone
}

// subnetZones returns the network zones of the subnets of network, sorted
// and without duplicates.
func subnetZones(network *hcloud.Network) []string {
	zones := make([]string, 0, len(network.Subnets))
	for _, subnet := range network.Subnets {
		zones = append(zones, string(subnet.NetworkZone))
	}

	slices.Sort(zones)

	return slices.Compact(zones)
}

func hasSubnetIn(network *hcloud.Network, zone hcloud.NetworkZone) bool {
	return slices.ContainsFunc(network.Subnets, func(subnet hcloud.NetworkSubnet) bool { return subnet.NetworkZone == zone })
}

// networkZone returns the network zone all subnets of network are in, or
// "" when there is no network, it has no subnet or its subnets are in
// several zones.
func networkZone(network *hcloud.Network) hcloud.NetworkZone {
	if network == nil || len(network.Subnets) == 0 {
		return ""
	}

	zone := network.Subnets[0].NetworkZone
	if !slices.ContainsFunc(network.Subnets, func(subnet hcloud.NetworkSubnet) bool { return subnet.NetworkZone != zone }) {
		return zone
	}

	return ""
}

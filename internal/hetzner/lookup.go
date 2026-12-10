package hetzner

import (
	"context"
	"net"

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
	// managed are the managed certificates labelled with the service; they
	// are looked up only when the spec wants one.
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

	if len(spec.ManagedCertificateDomains) > 0 {
		result.managed, err = c.managedCertificates(ctx, spec.ServiceUID)
		if err != nil {
			return nil, err
		}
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
// in zone when location is empty, could not take, those that do not exist
// included, and returns the location to create it in: location, else the
// one of the Primary IPs.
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

		located := ""
		zone := hcloud.NetworkZone("")

		if want.primary.Location != nil {
			located, zone = want.primary.Location.Name, want.primary.Location.NetworkZone
		}

		var problem string

		switch {
		case want.primary.Type != want.family:
			problem = "is not an " + string(want.family) + " address"
		case want.primary.Blocked:
			problem = "is blocked"
		case want.primary.AssigneeID != 0:
			problem = "is assigned to another resource"
		case location != "" && located != location:
			problem = "is in location " + quote(located) + ", not " + quote(location)
		case location == "" && spec.NetworkZone != "" && string(zone) != spec.NetworkZone:
			problem = "is in network zone " + quote(string(zone)) + ", not " + quote(spec.NetworkZone)
		}

		if problem != "" {
			return "", errors.Errorf("Primary IP %q %s", want.ref, problem)
		}

		location = located
	}

	return location, nil
}

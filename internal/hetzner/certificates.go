package hetzner

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
)

// maxCertificateName is the longest certificate name this layer creates,
// the length of a balancer name.
const maxCertificateName = 128

// managedCertificates lists the managed certificates labelled with
// serviceUID.
func (c *Client) managedCertificates(ctx context.Context, serviceUID string) ([]*hcloud.Certificate, error) {
	selector := OwnerLabel + "=" + serviceUID

	certificates, err := fetch(ctx, c, "list the certificates labelled "+selector, func() ([]*hcloud.Certificate, *hcloud.Response, error) {
		certificates, err := c.api.Certificate.AllWithOpts(ctx, hcloud.CertificateListOpts{LabelSelector: selector})

		return certificates, nil, errors.WithStack(err)
	})
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(certificates, func(certificate *hcloud.Certificate) bool {
		return certificate.Type != hcloud.CertificateTypeManaged
	}), nil
}

// convergeManagedCertificate finds the managed certificate for the
// domains of spec among found.managed, creates it named after balancer
// when there is none, and retries its issuance when it failed. It records
// in result whether the certificate is pending or failed, and returns its
// ID once it is issued, else 0. Hetzner refusing the create or the retry
// is recorded as a failure too and does not fail the reconcile, so the
// rest of the balancer still converges.
func (c *Client) convergeManagedCertificate(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec, found *found, result *Result) (int64, error) {
	if len(spec.ManagedCertificateDomains) == 0 {
		return 0, nil
	}

	want := domains(spec.ManagedCertificateDomains)

	i := slices.IndexFunc(found.managed, func(certificate *hcloud.Certificate) bool {
		return slices.Equal(domains(certificate.DomainNames), want)
	})

	var certificate *hcloud.Certificate

	if i >= 0 {
		certificate = found.managed[i]
	} else {
		name := certificateName(balancer.Name, want)

		created, err := c.createManagedCertificate(ctx, name, spec.ServiceUID, want)
		if rejected(err) {
			result.CertificatePending, result.CertificateFailed = true, "creating certificate "+quote(name)+" was refused: "+refusal(err)

			return 0, nil
		}

		if err != nil {
			return 0, err
		}

		certificate = created
	}

	issuance := hcloud.CertificateStatusTypePending
	if certificate.Status != nil {
		issuance = certificate.Status.Issuance
	}

	result.CertificatePending = issuance != hcloud.CertificateStatusTypeCompleted

	switch issuance {
	case hcloud.CertificateStatusTypeCompleted:
		return certificate.ID, nil
	case hcloud.CertificateStatusTypeFailed:
		result.CertificateFailed = issuanceError(certificate)

		// One retry per reconcile: the controller's cadence spaces the
		// attempts, so a user who fixes their DNS is not stuck.
		_, err := fetch(ctx, c, "retry the issuance of certificate "+quote(certificate.Name), func() (*hcloud.Action, *hcloud.Response, error) {
			return c.api.Certificate.RetryIssuance(ctx, certificate)
		})
		if rejected(err) {
			result.CertificateFailed += "; retrying the issuance of certificate " + quote(certificate.Name) + " was refused: " + refusal(err)

			return 0, nil
		}

		return 0, err
	case hcloud.CertificateStatusTypePending, hcloud.CertificateStatusTypeScheduled, hcloud.CertificateStatusTypeUnavailable:
	}

	return 0, nil
}

// createManagedCertificate asks Hetzner for a managed certificate called
// name for domains and does not wait for its issuance, which takes a
// while.
func (c *Client) createManagedCertificate(ctx context.Context, name, serviceUID string, domains []string) (*hcloud.Certificate, error) {
	created, err := fetch(ctx, c, "create certificate "+quote(name), func() (hcloud.CertificateCreateResult, *hcloud.Response, error) {
		return c.api.Certificate.CreateCertificate(ctx, hcloud.CertificateCreateOpts{
			Name:        name,
			Type:        hcloud.CertificateTypeManaged,
			DomainNames: domains,
			Labels:      map[string]string{OwnerLabel: serviceUID},
		})
	})
	if err != nil {
		return nil, err
	}

	return created.Certificate, nil
}

// deleteLeftovers deletes the managed certificates of the service in
// managed that the spec no longer asks for and no service of balancer
// uses, subject to deleteFree.
func (c *Client) deleteLeftovers(ctx context.Context, balancer *hcloud.LoadBalancer, spec *Spec, managed []*hcloud.Certificate) ([]CertificateInUse, error) {
	want := domains(spec.ManagedCertificateDomains)
	used := usedCertificates(balancer)

	var leftovers []*hcloud.Certificate

	for _, certificate := range managed {
		if slices.Equal(domains(certificate.DomainNames), want) || used[certificate.ID] {
			continue
		}

		leftovers = append(leftovers, certificate)
	}

	return c.deleteFree(ctx, leftovers, balancer.ID)
}

// deleteFree deletes each of certificates that nothing but the balancer
// with ID self uses, and returns the others: those Hetzner lists users
// for, and those it refuses to delete as in use.
func (c *Client) deleteFree(ctx context.Context, certificates []*hcloud.Certificate, self int64) ([]CertificateInUse, error) {
	var inUse []CertificateInUse

	for _, certificate := range certificates {
		users := usersOf(certificate, self)
		if len(users) > 0 {
			inUse = append(inUse, CertificateInUse{Name: certificate.Name, UsedBy: users})

			continue
		}

		err := c.call(ctx, "delete certificate "+quote(certificate.Name), func() (*hcloud.Response, error) {
			return c.api.Certificate.Delete(ctx, certificate)
		})
		if hcloud.IsError(err, hcloud.ErrorCodeResourceInUse) {
			inUse = append(inUse, CertificateInUse{Name: certificate.Name})

			continue
		}

		if err != nil {
			return inUse, err
		}
	}

	return inUse, nil
}

// usersOf names the users of certificate other than the balancer with ID
// self.
func usersOf(certificate *hcloud.Certificate, self int64) []string {
	var users []string

	for _, user := range certificate.UsedBy {
		if user.Type == hcloud.CertificateUsedByRefTypeLoadBalancer && user.ID == self {
			continue
		}

		users = append(users, fmt.Sprintf("%s %d", user.Type, user.ID))
	}

	return users
}

// usedCertificates returns the IDs of the certificates the services of
// balancer use.
func usedCertificates(balancer *hcloud.LoadBalancer) map[int64]bool {
	used := map[int64]bool{}

	for i := range balancer.Services {
		for _, certificate := range balancer.Services[i].HTTP.Certificates {
			used[certificate.ID] = true
		}
	}

	return used
}

// domains returns names lowercase, sorted and without duplicates.
func domains(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, strings.ToLower(name))
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// certificateName is the balancer name followed by a hash of domains, so
// that the certificate replacing one for other domains gets a name of its
// own; the balancer name is cut to keep it within maxCertificateName.
func certificateName(balancerName string, domains []string) string {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.Join(domains, ",")))
	suffix := fmt.Sprintf("-%08x", hash.Sum32())

	return balancerName[:min(len(balancerName), maxCertificateName-len(suffix))] + suffix
}

// refusal is Hetzner's reason for refusing a request, without the
// correlation ID of the answer, which differs on every answer.
func refusal(err error) string {
	return hcloud.StabilizeError(err).Error()
}

func issuanceError(certificate *hcloud.Certificate) string {
	if certificate.Status != nil && certificate.Status.Error != nil {
		if certificate.Status.Error.Message != "" {
			return certificate.Status.Error.Message
		}

		return string(certificate.Status.Error.Code)
	}

	return "the issuance failed"
}

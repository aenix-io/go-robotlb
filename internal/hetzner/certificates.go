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
		created, err := c.createManagedCertificate(ctx, balancer.Name, spec.ServiceUID, want)
		if rejected(err) {
			result.CertificatePending, result.CertificateFailed = true, err.Error()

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
			result.CertificateFailed += "; " + err.Error()

			return 0, nil
		}

		return 0, err
	case hcloud.CertificateStatusTypePending, hcloud.CertificateStatusTypeScheduled, hcloud.CertificateStatusTypeUnavailable:
	}

	return 0, nil
}

// createManagedCertificate asks Hetzner for a managed certificate for
// domains and does not wait for its issuance, which takes a while.
func (c *Client) createManagedCertificate(ctx context.Context, balancerName, serviceUID string, domains []string) (*hcloud.Certificate, error) {
	name := certificateName(balancerName, domains)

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

// deleteManagedCertificates deletes the managed certificates labelled with
// serviceUID, except the one with ID keep. It never deletes any other
// certificate.
func (c *Client) deleteManagedCertificates(ctx context.Context, serviceUID string, keep int64) error {
	certificates, err := c.managedCertificates(ctx, serviceUID)
	if err != nil {
		return err
	}

	return c.deleteCertificates(ctx, certificates, keep)
}

// deleteCertificates deletes certificates, except the one with ID keep.
func (c *Client) deleteCertificates(ctx context.Context, certificates []*hcloud.Certificate, keep int64) error {
	for _, certificate := range certificates {
		if certificate.ID == keep {
			continue
		}

		err := c.call(ctx, "delete certificate "+quote(certificate.Name), func() (*hcloud.Response, error) {
			return c.api.Certificate.Delete(ctx, certificate)
		})
		if err != nil {
			return err
		}
	}

	return nil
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

func issuanceError(certificate *hcloud.Certificate) string {
	if certificate.Status != nil && certificate.Status.Error != nil {
		if certificate.Status.Error.Message != "" {
			return certificate.Status.Error.Message
		}

		return string(certificate.Status.Error.Code)
	}

	return "the issuance failed"
}

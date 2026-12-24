package fakehcloud_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func addService(t *testing.T, api *hcloud.Client, balancer *hcloud.LoadBalancer, opts hcloud.LoadBalancerAddServiceOpts) error {
	t.Helper()

	action, _, err := api.LoadBalancer.AddService(t.Context(), balancer, opts)
	if err != nil {
		return err //nolint:wrapcheck // the tests assert on the API error
	}

	return api.Action.WaitFor(t.Context(), action) //nolint:wrapcheck // the tests assert on the API error
}

func tcpService(port int) hcloud.LoadBalancerAddServiceOpts {
	return hcloud.LoadBalancerAddServiceOpts{
		Protocol: hcloud.LoadBalancerServiceProtocolTCP, ListenPort: new(port), DestinationPort: new(30000 + port),
	}
}

func httpsService(port int, certificates ...int64) hcloud.LoadBalancerAddServiceOpts {
	refs := make([]*hcloud.Certificate, 0, len(certificates))
	for _, id := range certificates {
		refs = append(refs, &hcloud.Certificate{ID: id})
	}

	return hcloud.LoadBalancerAddServiceOpts{
		Protocol:        hcloud.LoadBalancerServiceProtocolHTTPS,
		ListenPort:      new(port),
		DestinationPort: new(30080),
		HTTP:            &hcloud.LoadBalancerAddServiceOptsHTTP{Certificates: refs},
	}
}

func TestFakeAddsAnHTTPSServiceWithTheAPIsDefaults(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	certificate := fake.AddCertificate(&schema.Certificate{Name: "uploaded"})
	balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web"})}
	api := client(t, fake)

	opts := httpsService(443, certificate)
	opts.HTTP.StickySessions = new(true)
	opts.HealthCheck = &hcloud.LoadBalancerAddServiceOptsHealthCheck{
		Protocol: hcloud.LoadBalancerServiceProtocolHTTP,
		Port:     new(30080),
		HTTP:     &hcloud.LoadBalancerAddServiceOptsHealthCheckHTTP{Domain: new("web.example.com"), Path: new("/healthz"), TLS: new(true)},
	}
	require.NoError(t, addService(t, api, balancer, opts))

	got, _, err := api.LoadBalancer.GetByID(t.Context(), balancer.ID)
	require.NoError(t, err)
	require.Len(t, got.Services, 1)

	svc := got.Services[0]
	assert.Equal(t, hcloud.LoadBalancerServiceProtocolHTTPS, svc.Protocol)
	require.Len(t, svc.HTTP.Certificates, 1)
	assert.Equal(t, certificate, svc.HTTP.Certificates[0].ID)
	assert.True(t, svc.HTTP.StickySessions)
	assert.Equal(t, "HCLBSTICKY", svc.HTTP.CookieName)
	assert.Equal(t, 300*time.Second, svc.HTTP.CookieLifetime)
	require.NotNil(t, svc.HealthCheck.HTTP)
	assert.Equal(t, "web.example.com", svc.HealthCheck.HTTP.Domain)
	assert.Equal(t, "/healthz", svc.HealthCheck.HTTP.Path)
	assert.Equal(t, []string{"2??", "3??"}, svc.HealthCheck.HTTP.StatusCodes)
	assert.True(t, svc.HealthCheck.HTTP.TLS)
}

func TestFakeRefusesHTTPSettingsTheAPIRefuses(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	certificate := fake.AddCertificate(&schema.Certificate{Name: "uploaded"})
	balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web"})}
	api := client(t, fake)

	tcpWithStickySessions := hcloud.LoadBalancerAddServiceOpts{
		Protocol: hcloud.LoadBalancerServiceProtocolTCP, ListenPort: new(81), DestinationPort: new(30081),
		HTTP: &hcloud.LoadBalancerAddServiceOptsHTTP{StickySessions: new(true)},
	}
	httpWithRedirect := hcloud.LoadBalancerAddServiceOpts{
		Protocol: hcloud.LoadBalancerServiceProtocolHTTP, ListenPort: new(82), DestinationPort: new(30082),
		HTTP: &hcloud.LoadBalancerAddServiceOptsHTTP{RedirectHTTP: new(true)},
	}

	for name, opts := range map[string]hcloud.LoadBalancerAddServiceOpts{
		"https without a certificate": httpsService(443),
		"https with an unknown one":   httpsService(443, 999),
		"sticky sessions over tcp":    tcpWithStickySessions,
		"redirect without https":      httpWithRedirect,
	} {
		require.Error(t, addService(t, api, balancer, opts), name)
	}

	got, ok := fake.Balancer(balancer.ID)
	require.True(t, ok)
	assert.Empty(t, got.Services)

	require.NoError(t, addService(t, api, balancer, httpsService(443, certificate)))
}

func TestFakeReservesPort80ForARedirectToHTTPS(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	certificate := fake.AddCertificate(&schema.Certificate{Name: "uploaded"})
	balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web"})}
	api := client(t, fake)

	redirect := httpsService(443, certificate)
	redirect.HTTP.RedirectHTTP = new(true)
	require.NoError(t, addService(t, api, balancer, redirect))

	requireAPIError(t, addService(t, api, balancer, tcpService(80)), "source_port_already_used")

	second := httpsService(8443, certificate)
	second.HTTP.RedirectHTTP = new(true)
	requireAPIError(t, addService(t, api, balancer, second), "source_port_already_used")
}

func requireServiceLimit(t *testing.T, err error, message string) {
	t.Helper()

	var apiErr hcloud.Error
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, hcloud.ErrorCode("resource_limit_exceeded"), apiErr.Code)
	assert.Equal(t, message, apiErr.Message)
	assert.Equal(t, http.StatusForbidden, apiErr.Response().StatusCode)
}

func TestFakeRefusesAServiceTheBalancerTypeHasNoPlaceFor(t *testing.T) {
	t.Parallel()

	for lbType, tt := range map[string]struct {
		holds   int
		message string
	}{
		"lb11": {holds: 5, message: "a load balancer cannot have more than 5 listeners"},
		"lb21": {holds: 15, message: "a load balancer cannot have more than 15 listeners"},
	} {
		t.Run(lbType, func(t *testing.T) {
			t.Parallel()

			fake := fakehcloud.New()
			balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web", LoadBalancerType: schema.LoadBalancerType{Name: lbType}})}
			api := client(t, fake)

			for i := range tt.holds {
				require.NoError(t, addService(t, api, balancer, tcpService(81+i)))
			}

			requireServiceLimit(t, addService(t, api, balancer, tcpService(8080)), tt.message)

			got, ok := fake.Balancer(balancer.ID)
			require.True(t, ok)
			assert.Len(t, got.Services, tt.holds)
		})
	}
}

func TestFakeCountsARedirectToHTTPSAsOneService(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	certificate := fake.AddCertificate(&schema.Certificate{Name: "uploaded"})
	balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web"})}
	api := client(t, fake)

	for port := 81; port <= 84; port++ {
		require.NoError(t, addService(t, api, balancer, tcpService(port)))
	}

	redirect := httpsService(443, certificate)
	redirect.HTTP.RedirectHTTP = new(true)
	require.NoError(t, addService(t, api, balancer, redirect), "the port 80 the redirect holds took a place")

	requireServiceLimit(t, addService(t, api, balancer, tcpService(80)), "a load balancer cannot have more than 5 listeners")
}

func TestFakeCreatesAManagedCertificatePendingUntilItIsIssued(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	api := client(t, fake)

	created, _, err := api.Certificate.CreateCertificate(t.Context(), hcloud.CertificateCreateOpts{
		Name: "web.shop", Type: hcloud.CertificateTypeManaged, DomainNames: []string{"web.example.com"},
		Labels: map[string]string{"robotlb/service-uid": "uid-1"},
	})
	require.NoError(t, err)
	require.NotNil(t, created.Action, "a managed certificate comes with the action of its issuance")
	assert.Equal(t, hcloud.CertificateStatusTypePending, created.Certificate.Status.Issuance)

	require.NoError(t, fake.SetCertificateIssuance(created.Certificate.ID, "failed"))

	failed, _, err := api.Certificate.GetByID(t.Context(), created.Certificate.ID)
	require.NoError(t, err)
	assert.Equal(t, hcloud.CertificateStatusTypeFailed, failed.Status.Issuance)
	assert.Nil(t, failed.Status.Error, "a failed issuance set without a reason carries no error")

	require.NoError(t, fake.SetCertificateIssuance(created.Certificate.ID, "completed"))

	issued, _, err := api.Certificate.GetByID(t.Context(), created.Certificate.ID)
	require.NoError(t, err)
	assert.Equal(t, hcloud.CertificateStatusTypeCompleted, issued.Status.Issuance)
	assert.Equal(t, []string{"web.example.com"}, issued.DomainNames)
	assert.Equal(t, hcloud.CertificateTypeManaged, issued.Type)

	require.Error(t, fake.SetCertificateIssuance(999, "completed"))
	require.Error(t, fake.SetCertificateIssuance(created.Certificate.ID, "almost"))
}

func TestFakeListsCertificatesByLabelSelectorAndName(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.AddCertificate(&schema.Certificate{Name: "ours", Labels: map[string]string{"robotlb/service-uid": "uid-1"}})
	fake.AddCertificate(&schema.Certificate{Name: "theirs"})
	api := client(t, fake)

	labelled, err := api.Certificate.AllWithOpts(t.Context(), hcloud.CertificateListOpts{ListOpts: hcloud.ListOpts{LabelSelector: "robotlb/service-uid=uid-1"}})
	require.NoError(t, err)
	require.Len(t, labelled, 1)
	assert.Equal(t, "ours", labelled[0].Name)

	named, _, err := api.Certificate.GetByName(t.Context(), "theirs")
	require.NoError(t, err)
	require.NotNil(t, named)
	assert.Equal(t, hcloud.CertificateTypeUploaded, named.Type)
}

func TestFakeRefusesToDeleteACertificateABalancerUses(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	used := fake.AddCertificate(&schema.Certificate{Name: "used"})
	unused := fake.AddCertificate(&schema.Certificate{Name: "unused"})
	balancer := &hcloud.LoadBalancer{ID: fake.AddBalancer(&schema.LoadBalancer{Name: "web"})}
	api := client(t, fake)
	require.NoError(t, addService(t, api, balancer, httpsService(443, used)))

	_, err := api.Certificate.Delete(t.Context(), &hcloud.Certificate{ID: used})
	require.Error(t, err)

	_, err = api.Certificate.Delete(t.Context(), &hcloud.Certificate{ID: unused})
	require.NoError(t, err)

	_, ok := fake.Certificate(used)
	assert.True(t, ok)
	_, ok = fake.Certificate(unused)
	assert.False(t, ok)
}

func TestFakeRetriesTheIssuanceOfAFailedManagedCertificateOnly(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	failed := fake.AddCertificate(&schema.Certificate{
		Name: "failed", Type: "managed", DomainNames: []string{"web.example.com"},
		Status: &schema.CertificateStatusRef{Issuance: "failed"},
	})
	issued := fake.AddCertificate(&schema.Certificate{Name: "issued", Type: "managed", DomainNames: []string{"api.example.com"}})
	api := client(t, fake)

	action, _, err := api.Certificate.RetryIssuance(t.Context(), &hcloud.Certificate{ID: failed})
	require.NoError(t, err)
	require.NoError(t, api.Action.WaitFor(t.Context(), action))

	got, ok := fake.Certificate(failed)
	require.True(t, ok)
	assert.Equal(t, "pending", got.Status.Issuance)

	_, _, err = api.Certificate.RetryIssuance(t.Context(), &hcloud.Certificate{ID: issued})
	require.Error(t, err, "a certificate that did not fail has nothing to retry")
}

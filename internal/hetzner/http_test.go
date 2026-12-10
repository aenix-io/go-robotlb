package hetzner_test

import (
	json "encoding/json/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// httpsService is an https service on 443 to node port 30443 with the
// given certificates, checked over HTTPS.
func httpsService(certificates ...string) hetzner.Service {
	svc := tcpService(443, 30443)
	svc.Protocol = hetzner.ServiceHTTPS
	svc.HTTP = &hetzner.HTTPOptions{Certificates: certificates}
	svc.HealthCheck.Protocol = hetzner.HealthCheckHTTP
	svc.HealthCheck.Path = "/healthz"
	svc.HealthCheck.HTTP = &hetzner.HTTPCheck{TLS: true}

	return svc
}

// httpsSchema is httpsService with certificate IDs as the API reports it,
// defaults filled in.
func httpsSchema(certificates ...int64) schema.LoadBalancerService {
	return schema.LoadBalancerService{
		Protocol: "https", ListenPort: 443, DestinationPort: 30443,
		HTTP: &schema.LoadBalancerServiceHTTP{CookieName: "HCLBSTICKY", CookieLifetime: 300, Certificates: certificates},
		HealthCheck: &schema.LoadBalancerServiceHealthCheck{
			Protocol: "http", Port: 30443, Interval: 15, Timeout: 10, Retries: 3,
			HTTP: &schema.LoadBalancerServiceHealthCheckHTTP{Path: "/healthz", StatusCodes: []string{"2??", "3??"}, TLS: true},
		},
	}
}

// withServices makes a spec ask for exactly services.
func withServices(services ...hetzner.Service) func(*hetzner.Spec) {
	return func(s *hetzner.Spec) { s.Services = services }
}

// requestsTo returns the bodies of the mutating requests whose path ends
// in suffix.
func requestsTo(h *harness, suffix string) []string {
	var bodies []string

	for _, request := range h.fake.Mutations() {
		if strings.HasSuffix(request.Path, suffix) {
			bodies = append(bodies, request.Body)
		}
	}

	return bodies
}

func TestHTTPSServiceIsAddedWithItsCertificatesRedirectAndStickySessions(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	byName := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	byID := h.fake.AddCertificate(&schema.Certificate{Name: "other-cert"})
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	svc := httpsService("web-cert", strconv.FormatInt(byID, 10))
	svc.HTTP.RedirectHTTP, svc.HTTP.StickySessions, svc.HTTP.CookieName, svc.HTTP.CookieLifetime = true, true, "SESSION", 10*time.Minute
	svc.HealthCheck.HTTP.Domain, svc.HealthCheck.HTTP.StatusCodes = "web.example.com", []string{"200"}

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(svc)))
	require.NoError(t, err)

	added := requestsTo(h, "/actions/add_service")
	require.Len(t, added, 1)

	var body schema.LoadBalancerActionAddServiceRequest

	require.NoError(t, json.Unmarshal([]byte(added[0]), &body))
	assert.Equal(t, "https", body.Protocol)
	require.NotNil(t, body.HTTP)
	require.NotNil(t, body.HTTP.Certificates)
	assert.ElementsMatch(t, []int64{byName, byID}, *body.HTTP.Certificates)

	got := h.only(t).Services
	require.Len(t, got, 1)

	options := got[0].HTTP
	require.NotNil(t, options)
	assert.True(t, options.RedirectHTTP)
	assert.True(t, options.StickySessions)
	assert.Equal(t, "SESSION", options.CookieName)
	assert.Equal(t, 600, options.CookieLifetime)

	check := got[0].HealthCheck.HTTP
	require.NotNil(t, check)
	assert.Equal(t, "web.example.com", check.Domain)
	assert.Equal(t, []string{"200"}, check.StatusCodes)
	assert.True(t, check.TLS)
}

func TestHTTPSServiceThatMatchesWithTheAPIsDefaultsGetsNoCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{httpsSchema(certificate)}
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(httpsService("web-cert"))))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())

	h = newHarness(t)
	first := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	second := h.fake.AddCertificate(&schema.Certificate{Name: "api-cert"})
	seed = owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{httpsSchema(second, first)}
	h.fake.AddBalancer(seed)

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(httpsService("api-cert", "web-cert"))))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations(), "the same certificates in another order count as a change")
}

func TestEveryHTTPSettingThatDiffersIsUpdatedNeverDeletedOrAddedAgain(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*hetzner.Service){
		"protocol":        func(s *hetzner.Service) { s.Protocol = hetzner.ServiceHTTP; s.HTTP.Certificates = nil },
		"certificates":    func(s *hetzner.Service) { s.HTTP.Certificates = []string{"other-cert"} },
		"redirect":        func(s *hetzner.Service) { s.HTTP.RedirectHTTP = true },
		"sticky sessions": func(s *hetzner.Service) { s.HTTP.StickySessions = true },
		"cookie name":     func(s *hetzner.Service) { s.HTTP.CookieName = "SESSION" },
		"cookie lifetime": func(s *hetzner.Service) { s.HTTP.CookieLifetime = time.Hour },
		"check domain":    func(s *hetzner.Service) { s.HealthCheck.HTTP.Domain = "web.example.com" },
		"check path":      func(s *hetzner.Service) { s.HealthCheck.Path = "/ready" },
		"check codes":     func(s *hetzner.Service) { s.HealthCheck.HTTP.StatusCodes = []string{"200"} },
		"check tls":       func(s *hetzner.Service) { s.HealthCheck.HTTP.TLS = false },
	} {
		h := newHarness(t)
		certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
		h.fake.AddCertificate(&schema.Certificate{Name: "other-cert"})

		seed := owned("uid-1", targetsOf(nodes...)...)
		seed.Services = []schema.LoadBalancerService{httpsSchema(certificate)}
		h.fake.AddBalancer(seed)

		svc := httpsService("web-cert")
		change(&svc)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(svc)))
		require.NoError(t, err, name)
		assert.Equal(t, []string{"update_service"}, commands(h.fake.Journal()), name)

		h.fake.ResetJournal()

		_, err = h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(svc)))
		require.NoError(t, err, name)
		assert.Empty(t, h.fake.Mutations(), "the update did not carry the %s", name)
	}
}

func TestCertificateThatDoesNotExistIsAnErrorNamingItBeforeAnyChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(httpsService("missing-cert"))))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"missing-cert"`)
	assert.Empty(t, h.fake.Mutations())
}

func TestSpecsAPIWouldRefuseAreRejectedBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	plain80 := tcpService(80, 30080)
	redirect := httpsService("web-cert")
	redirect.HTTP.RedirectHTTP = true

	tcpWithRedirect := tcpService(81, 30081)
	tcpWithRedirect.HTTP = &hetzner.HTTPOptions{RedirectHTTP: true}

	tcpWithStickySessions := tcpService(82, 30082)
	tcpWithStickySessions.HTTP = &hetzner.HTTPOptions{StickySessions: true}

	tcpWithCertificate := tcpService(83, 30083)
	tcpWithCertificate.HTTP = &hetzner.HTTPOptions{Certificates: []string{"web-cert"}}

	tcpWithTLSCheck := tcpService(84, 30084)
	tcpWithTLSCheck.HealthCheck.HTTP = &hetzner.HTTPCheck{TLS: true}

	secondRedirect := httpsService("web-cert")
	secondRedirect.ListenPort = 8443
	secondRedirect.HTTP.RedirectHTTP = true

	udp := tcpService(85, 30085)
	udp.Protocol = "udp"

	httpWithCertificate := httpsService("web-cert")
	httpWithCertificate.Protocol = hetzner.ServiceHTTP

	httpWithRedirect := httpsService()
	httpWithRedirect.Protocol = hetzner.ServiceHTTP
	httpWithRedirect.HTTP.RedirectHTTP = true

	tcpWithCookieName := tcpService(86, 30086)
	tcpWithCookieName.HTTP = &hetzner.HTTPOptions{CookieName: "SESSION"}

	tcpWithCookieLifetime := tcpService(87, 30087)
	tcpWithCookieLifetime.HTTP = &hetzner.HTTPOptions{CookieLifetime: time.Minute}

	withOptions := func(change func(*hetzner.HTTPOptions, *hetzner.HealthCheck)) hetzner.Service {
		svc := httpsService("web-cert")
		change(svc.HTTP, &svc.HealthCheck)

		return svc
	}

	for name, services := range map[string][]hetzner.Service{
		"redirect next to a service on port 80": {plain80, redirect},
		"two redirects":                         {redirect, secondRedirect},
		"https without a certificate":           {httpsService()},
		"redirect over tcp":                     {tcpWithRedirect},
		"sticky sessions over tcp":              {tcpWithStickySessions},
		"certificates over tcp":                 {tcpWithCertificate},
		"tls on a tcp check":                    {tcpWithTLSCheck},
		"cookie lifetime under 30s": {withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieLifetime = 29 * time.Second
		})},
		"cookie lifetime over a day": {withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieLifetime = 24*time.Hour + time.Second
		})},
		"cookie lifetime with a fraction": {withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieLifetime = 90*time.Second + 500*time.Millisecond
		})},
		"cookie name over 100": {withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieName = strings.Repeat("c", 101)
		})},
		"check domain over 128": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.Domain = strings.Repeat("d", 129)
		})},
		"check path over 256":       {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) { c.Path = "/" + strings.Repeat("p", 256) })},
		"http check without a path": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) { c.Path = "" })},
		"over 20 status codes": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.StatusCodes = slices.Repeat([]string{"200"}, 21)
		})},
		"check path with a space": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.Path = "/my health"
		})},
		"check domain with a space": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.Domain = "my host"
		})},
		"check domain with a percent": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.Domain = "my%20host"
		})},
		"check domain with a backslash": {withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.Domain = `my\host`
		})},
		"unknown protocol":         {udp},
		"certificates over http":   {httpWithCertificate},
		"redirect over http":       {httpWithRedirect},
		"cookie name over tcp":     {tcpWithCookieName},
		"cookie lifetime over tcp": {tcpWithCookieLifetime},
	} {
		h := newHarness(t)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(services...)))
		require.Error(t, err, name)
		assert.Empty(t, h.fake.Journal(), name)
	}
}

func TestHTTPSServiceWithoutHTTPOptionsUsesTheManagedCertificate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	svc := httpsService()
	svc.HTTP = nil

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), svc), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	}))
	require.NoError(t, err)

	https := h.only(t).Services
	i := slices.IndexFunc(https, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 443 })
	require.GreaterOrEqual(t, i, 0)
	require.NotNil(t, https[i].HTTP)
	assert.Equal(t, []int64{certificate}, https[i].HTTP.Certificates)
}

func TestTurningARedirectOnDeletesTheServiceOnPort80First(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{httpsSchema(certificate), serviceSchema(tcpService(80, 30080))}
	h.fake.AddBalancer(seed)

	svc := httpsService("web-cert")
	svc.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(svc)))
	require.NoError(t, err)
	assert.Equal(t, []string{"delete_service", "update_service"}, commands(h.fake.Journal()))
}

func TestMovingTheRedirectTurnsItOffBeforeItIsTurnedOn(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	alternate := httpsSchema(certificate)
	alternate.ListenPort = 8443
	redirecting := httpsSchema(certificate)
	redirecting.HTTP.RedirectHTTP = true

	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{alternate, redirecting}
	id := h.fake.AddBalancer(seed)

	moved := httpsService("web-cert")
	moved.ListenPort = 8443
	moved.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(httpsService("web-cert"), moved)))
	require.NoError(t, err)
	assert.Equal(t, []string{"update_service", "update_service"}, commands(h.fake.Journal()))

	services := h.balancer(t, id).Services
	i := slices.IndexFunc(services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 8443 })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, services[i].HTTP.RedirectHTTP)
}

func TestPort80OfARedirectToHTTPSIsNeverDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	redirect := httpsSchema(certificate)
	redirect.HTTP.RedirectHTTP = true

	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{redirect, {Protocol: "http", ListenPort: 80, DestinationPort: 80}}
	h.fake.AddBalancer(seed)

	svc := httpsService("web-cert")
	svc.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(svc)))
	require.NoError(t, err)
	assert.Empty(t, requestsTo(h, "/actions/delete_service"))
}

// managed returns a managed certificate labelled for uid with domains,
// issued as status says.
func managed(uid, name, status string, domains ...string) *schema.Certificate {
	return &schema.Certificate{
		Name: name, Type: "managed", DomainNames: domains,
		Labels: map[string]string{hetzner.OwnerLabel: uid},
		Status: &schema.CertificateStatusRef{Issuance: status},
	}
}

// withManagedCertificate makes a spec ask for one https service that
// terminates with the managed certificate for domains.
func withManagedCertificate(domains ...string) func(*hetzner.Spec) {
	return func(s *hetzner.Spec) {
		s.Services = []hetzner.Service{tcpService(80, 30080), httpsService()}
		s.ManagedCertificateDomains = domains
	}
}

func TestManagedCertificateIsCreatedLabelledAndNamedAfterTheBalancer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Name = "web"
	h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com", "www.example.com")))
	require.NoError(t, err, "a certificate that is not issued yet does not fail the reconcile")
	assert.True(t, result.CertificatePending)

	certificates := h.fake.Certificates()
	require.Len(t, certificates, 1)
	assert.Equal(t, "managed", certificates[0].Type)
	assert.ElementsMatch(t, []string{"web.example.com", "www.example.com"}, certificates[0].DomainNames)
	assert.Equal(t, "uid-1", certificates[0].Labels[hetzner.OwnerLabel])
	assert.True(t, strings.HasPrefix(certificates[0].Name, "web-"), "not named after the balancer: "+certificates[0].Name)

	assert.Empty(t, requestsTo(h, "/actions/add_service"), "the https service waits for its certificate")
}

func TestIssuedManagedCertificateIsPutOnTheHTTPSServicesAndReused(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
	require.NoError(t, err)
	assert.False(t, result.CertificatePending)
	assert.Len(t, h.fake.Certificates(), 1, "the issued certificate was not reused")

	https := h.only(t).Services
	i := slices.IndexFunc(https, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 443 })
	require.GreaterOrEqual(t, i, 0)
	require.NotNil(t, https[i].HTTP)
	assert.Equal(t, []int64{certificate}, https[i].HTTP.Certificates)
}

func TestManagedCertificateForOtherDomainsIsReplacedOnceTheNewOneIsIssued(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(old))
	h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)
	assert.Empty(t, requestsTo(h, "/actions/update_service"), "the listener moved to a certificate that is not issued")
	_, kept := h.fake.Certificate(old)
	require.True(t, kept, "the old certificate went before the new one was issued")

	var fresh int64

	for _, certificate := range h.fake.Certificates() {
		if certificate.ID != old {
			fresh = certificate.ID
		}
	}

	require.NotZero(t, fresh)
	require.NoError(t, h.fake.SetCertificateIssuance(fresh, "completed"))
	h.fake.ResetJournal()

	result, err = h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
	require.NoError(t, err)
	assert.False(t, result.CertificatePending)
	assert.Equal(t, []string{"update_service", "DELETE /certificates/" + strconv.FormatInt(old, 10)}, commands(h.fake.Journal()))
}

func TestHTTPSServiceWaitingForTheManagedCertificateKeepsItsCertificatesAndTakesItsOtherSettings(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(old))
	h.fake.AddBalancer(seed)

	moved := httpsService()
	moved.DestinationPort = 30444
	moved.HealthCheck.Port = 30444

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), moved), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	}))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)

	https := h.only(t).Services
	i := slices.IndexFunc(https, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 443 })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, 30444, https[i].DestinationPort, "the node port waited for the certificate")
	require.NotNil(t, https[i].HTTP)
	assert.Equal(t, []int64{old}, https[i].HTTP.Certificates, "the service lost its certificate before the new one was issued")
}

func TestHTTPSServiceIsNeitherAddedNorConvertedBeforeTheManagedCertificateIsIssued(t *testing.T) {
	t.Parallel()

	for name, services := range map[string][]schema.LoadBalancerService{
		"no service on the port":    nil,
		"a tcp service on the port": {serviceSchema(tcpService(443, 30443))},
	} {
		h := newHarness(t)
		seed := owned("uid-1", targetsOf(nodes...)...)
		seed.Services = append(seed.Services, services...)
		h.fake.AddBalancer(seed)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		require.NoError(t, err, name)
		assert.Empty(t, requestsTo(h, "/actions/add_service"), name)
		assert.Empty(t, requestsTo(h, "/actions/update_service"), name)
	}
}

func TestFailedIssuanceIsReportedWithoutFailingTheReconcile(t *testing.T) {
	t.Parallel()

	for reason, status := range map[string]*schema.Error{
		"DNS validation failed":    {Code: "ca_dns_validation_failed", Message: "DNS validation failed"},
		"ca_dns_validation_failed": {Code: "ca_dns_validation_failed"},
		"the issuance failed":      nil,
	} {
		h := newHarness(t)
		failed := managed("uid-1", "web.shop-cert", "failed", "web.example.com")
		failed.Status.Error = status
		h.fake.AddCertificate(failed)
		h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

		result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		require.NoError(t, err, reason)
		assert.Equal(t, reason, result.CertificateFailed)
		assert.True(t, result.CertificatePending, "a failed certificate is not issued: %s", reason)
	}
}

func TestFailedIssuanceIsRetriedOncePerReconcileAndNeverWhileItRuns(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	failed := managed("uid-1", "web.shop-cert", "failed", "web.example.com")
	failed.Status.Error = &schema.Error{Code: "ca_dns_validation_failed", Message: "DNS validation failed"}
	certificate := h.fake.AddCertificate(failed)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
	retry := "/certificates/" + strconv.FormatInt(certificate, 10) + "/actions/retry"

	for reconcile := range 2 {
		require.NoError(t, h.fake.SetCertificateIssuance(certificate, "failed"))

		result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		require.NoError(t, err)
		assert.NotEmpty(t, result.CertificateFailed)
		assert.Len(t, requestsTo(h, retry), reconcile+1, "retries after reconcile %d", reconcile+1)
	}

	h.fake.ResetJournal()

	for _, status := range []string{"pending", "completed"} {
		require.NoError(t, h.fake.SetCertificateIssuance(certificate, status))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		require.NoError(t, err)
		assert.Empty(t, requestsTo(h, retry), status)
	}
}

func TestReleaseDeletesOnlyTheManagedCertificatesLabelledWithTheService(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	ours := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	theirs := h.fake.AddCertificate(managed("uid-2", "api.shop-cert", "completed", "api.example.com"))
	uploaded := h.fake.AddCertificate(&schema.Certificate{Name: "web.shop-cert-uploaded"})
	labelledUpload := h.fake.AddCertificate(&schema.Certificate{Name: "web.shop-by-hand", Labels: map[string]string{hetzner.OwnerLabel: "uid-1"}})
	h.fake.AddBalancer(owned("uid-1"))

	require.NoError(t, h.client.Release(t.Context(), "uid-1"))

	_, ok := h.fake.Certificate(ours)
	assert.False(t, ok, "the service's managed certificate outlived the release")

	for _, id := range []int64{theirs, uploaded, labelledUpload} {
		_, ok := h.fake.Certificate(id)
		assert.True(t, ok, "certificate %d was deleted", id)
	}

	deletes := []string{}

	for _, request := range h.fake.Mutations() {
		if request.Method == http.MethodDelete {
			deletes = append(deletes, request.Path)
		}
	}

	require.Len(t, deletes, 2)
	assert.True(t, strings.HasPrefix(deletes[0], "/load_balancers/"), "the certificate went before the balancer that used it")
	assert.Equal(t, "/certificates/"+strconv.FormatInt(ours, 10), deletes[1])
}

func TestPort80IsKeptWhileTheRedirectThatTakesItWaitsForTheManagedCertificate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, serviceSchema(tcpService(443, 30443)))
	h.fake.AddBalancer(seed)

	redirect := httpsService()
	redirect.HTTP.RedirectHTTP = true
	spec := newSpec("uid-1", withServices(redirect), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	})

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	require.True(t, result.CertificatePending)
	assert.Empty(t, requestsTo(h, "/actions/delete_service"), "port 80 went before the redirect could take it")
	assert.Len(t, h.only(t).Services, 2)

	certificates := h.fake.Certificates()
	require.Len(t, certificates, 1)
	require.NoError(t, h.fake.SetCertificateIssuance(certificates[0].ID, "completed"))
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.Equal(t, []string{"delete_service", "update_service"}, commands(h.fake.Journal()))

	services := h.only(t).Services
	require.Len(t, services, 1)
	require.NotNil(t, services[0].HTTP)
	assert.True(t, services[0].HTTP.RedirectHTTP)
}

func TestSpecsAtTheAPIsLimitsAreAccepted(t *testing.T) {
	t.Parallel()

	withOptions := func(change func(*hetzner.HTTPOptions, *hetzner.HealthCheck)) hetzner.Service {
		svc := httpsService("web-cert")
		change(svc.HTTP, &svc.HealthCheck)

		return svc
	}

	sticky := httpsService()
	sticky.Protocol = hetzner.ServiceHTTP
	sticky.HTTP = &hetzner.HTTPOptions{StickySessions: true, CookieName: "SESSION", CookieLifetime: time.Minute}

	for name, svc := range map[string]hetzner.Service{
		"cookie name of 100": withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieName = strings.Repeat("c", 100)
		}),
		"cookie lifetime of 30s": withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieLifetime = 30 * time.Second
		}),
		"cookie lifetime of a day": withOptions(func(o *hetzner.HTTPOptions, _ *hetzner.HealthCheck) {
			o.CookieLifetime = 24 * time.Hour
		}),
		"check path of 256": withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.Path = "/" + strings.Repeat("p", 255)
		}),
		"check domain of 128": withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.Domain = strings.Repeat("d", 128)
		}),
		"20 status codes": withOptions(func(_ *hetzner.HTTPOptions, c *hetzner.HealthCheck) {
			c.HTTP.StatusCodes = slices.Repeat([]string{"200"}, 20)
		}),
		"sticky sessions over http": sticky,
	} {
		h := newHarness(t)
		h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
		h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), svc)))
		require.NoError(t, err, name)
		assert.Len(t, requestsTo(h, "/actions/add_service"), 1, name)
	}
}

func TestPort80IsKeptWhileANewRedirectWaitsForTheManagedCertificate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	redirect := httpsService()
	redirect.HTTP.RedirectHTTP = true

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(redirect), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	}))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)
	assert.Empty(t, requestsTo(h, "/actions/delete_service"), "port 80 went before the redirect could take it")
	assert.Len(t, h.only(t).Services, 1)
}

func TestRedirectIsTurnedOnWithTheCurrentCertificatesWhileTheManagedOneIsPending(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append([]schema.LoadBalancerService{httpsSchema(old)}, seed.Services...)
	h.fake.AddBalancer(seed)

	redirect := httpsService()
	redirect.HTTP.RedirectHTTP = true

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(redirect), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	}))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)
	assert.Equal(t, []string{"POST /certificates", "delete_service", "update_service"}, commands(h.fake.Journal()))

	services := h.only(t).Services
	require.Len(t, services, 1)
	require.NotNil(t, services[0].HTTP)
	assert.True(t, services[0].HTTP.RedirectHTTP)
	assert.Equal(t, []int64{old}, services[0].HTTP.Certificates)
}

func TestManagedCertificateIsMatchedByItsDomainsInAnyOrder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com", "www.example.com"))
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("www.example.com", "web.example.com")))
	require.NoError(t, err)
	assert.False(t, result.CertificatePending)
	assert.Empty(t, requestsTo(h, "/certificates"), "the certificate for the same domains was created again")

	add := requestsTo(h, "/actions/add_service")
	require.Len(t, add, 1)
	assert.Contains(t, add[0], strconv.FormatInt(certificate, 10))
}

func TestManagedCertificateForOtherDomainsGetsANameOfItsOwn(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("old.example.com")))
	require.NoError(t, err)

	first := h.fake.Certificates()
	require.Len(t, first, 1)
	require.NoError(t, h.fake.SetCertificateIssuance(first[0].ID, "completed"))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)

	certificates := h.fake.Certificates()
	require.Len(t, certificates, 2, "the certificate for the new domains was not created")
	assert.NotEqual(t, certificates[0].Name, certificates[1].Name)
}

func TestReleaseDeletesTheManagedCertificatesOnlyOnceEveryBalancerOfTheServiceIsGone(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	stuck := h.fake.AddBalancer(owned("uid-1"))
	second := owned("uid-1")
	second.Name = "web"
	h.fake.AddBalancer(second)
	h.fake.Fail(fault(http.MethodDelete, balancerPath(stuck), "forbidden", http.StatusForbidden, 1))

	require.Error(t, h.client.Release(t.Context(), "uid-1"))

	for _, request := range h.fake.Mutations() {
		assert.False(t, strings.HasPrefix(request.Path, "/certificates"), "%s %s while a balancer stays", request.Method, request.Path)
	}

	_, ok := h.fake.Certificate(certificate)
	require.True(t, ok)
	require.Len(t, h.fake.Balancers(), 1)

	require.NoError(t, h.client.Release(t.Context(), "uid-1"), "the next release retries the balancer and the certificates")
	assert.Empty(t, h.fake.Balancers())

	_, ok = h.fake.Certificate(certificate)
	assert.False(t, ok)
}

func TestCertificateNamedByEveryListenerIsLookedUpOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	alt := httpsService("web-cert")
	alt.ListenPort, alt.DestinationPort, alt.HealthCheck.Port = 8443, 30444, 30444

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpsService("web-cert"), alt)))
	require.NoError(t, err)

	lookups := 0

	for _, request := range h.fake.Journal() {
		if request.Method == http.MethodGet && request.Path == "/certificates" {
			lookups++
		}
	}

	assert.Equal(t, 1, lookups)
}

func TestServiceWithoutManagedCertificateDomainsLooksUpNoManagedCertificate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	for _, request := range h.fake.Journal() {
		assert.False(t, strings.HasPrefix(request.Path, "/certificates"), "%s %s", request.Method, request.Path)
	}
}

func TestRefusedManagedCertificateRequestIsReportedAndStopsNothingElse(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		seed  *schema.Certificate
		match func(fakehcloud.Request) bool
		code  string
	}{
		"create": {nil, fakehcloud.Call(http.MethodPost, "/certificates"), "resource_limit_exceeded"},
		"retry of a failed issuance": {
			managed("uid-1", "web.shop-cert", "failed", "web.example.com"),
			fakehcloud.Call(http.MethodPost, "/actions/retry"),
			"dns_zone_not_found",
		},
	} {
		h := newHarness(t)
		if tc.seed != nil {
			h.fake.AddCertificate(tc.seed)
		}

		h.fake.AddBalancer(owned("uid-1"))
		h.fake.Fail(fakehcloud.Fault{Match: tc.match, Status: http.StatusUnprocessableEntity, Code: tc.code})

		result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		require.NoError(t, err, name)
		assert.True(t, result.CertificatePending, name)
		assert.Contains(t, result.CertificateFailed, tc.code, name)
		assert.ElementsMatch(t, nodes, ipTargets(new(h.only(t))), "the targets waited for the certificate: %s", name)

		h = newHarness(t)
		if tc.seed != nil {
			h.fake.AddCertificate(tc.seed)
		}

		// Everything else already converged, so only the certificate step
		// can make this reconcile fail.
		h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
		h.fake.Fail(fakehcloud.Fault{Match: tc.match, Times: 1, Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Header: rateLimitHeaders})

		_, err = h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
		requireClass(t, err, hetzner.ErrRateLimited)
	}
}

func TestReleaseFailsWhenTheManagedCertificatesCannotBeListed(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fault(http.MethodGet, "/certificates", "forbidden", http.StatusForbidden, 0))

	require.Error(t, h.client.Release(t.Context(), "uid-1"))

	_, ok := h.fake.Certificate(certificate)
	assert.True(t, ok)
}

package hetzner_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func certificatePath(id int64) string {
	return "/certificates/" + strconv.FormatInt(id, 10)
}

// deletedCertificates returns the paths of the certificate deletes the
// fake received.
func deletedCertificates(h *harness) []string {
	var paths []string

	for _, request := range h.fake.Mutations() {
		if request.Method == http.MethodDelete && strings.HasPrefix(request.Path, "/certificates/") {
			paths = append(paths, request.Path)
		}
	}

	return paths
}

func certificateExists(h *harness, id int64) bool {
	_, ok := h.fake.Certificate(id)

	return ok
}

// otherBalancer seeds a balancer of another service whose https service
// uses certificate, and returns its ID.
func otherBalancer(h *harness, certificate int64) int64 {
	other := owned("uid-2")
	other.Name = "shop.other"
	other.Services = []schema.LoadBalancerService{httpsSchema(certificate)}

	return h.fake.AddBalancer(other)
}

func TestSupersededManagedCertificateAnotherBalancerUsesIsKeptUntilItIsFree(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
	h.fake.AddCertificate(managed("uid-1", "web.shop-new", "completed", "web.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(old))
	h.fake.AddBalancer(seed)
	other := otherBalancer(h, old)

	spec := newSpec("uid-1", withManagedCertificate("web.example.com"))

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err, "a certificate in use elsewhere does not fail the reconcile")
	assert.Empty(t, deletedCertificates(h), "a certificate another balancer uses was deleted")
	assert.True(t, certificateExists(h, old))
	assert.Equal(t, []hetzner.CertificateInUse{{Name: "web.shop-old", UsedBy: []string{"load_balancer " + strconv.FormatInt(other, 10)}}},
		result.CertificatesInUse)

	require.NoError(t, h.release(t, "uid-2"))
	h.fake.ResetJournal()

	result, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.Equal(t, []string{certificatePath(old)}, deletedCertificates(h), "the certificate was not deleted once free")
	assert.Empty(t, result.CertificatesInUse)
}

func TestSupersededManagedCertificateHetznerReportsInUseIsKeptAndRetriedLater(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
	h.fake.AddCertificate(managed("uid-1", "web.shop-new", "completed", "web.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(old))
	h.fake.AddBalancer(seed)
	h.fake.Fail(fault(http.MethodDelete, certificatePath(old), "resource_in_use", http.StatusUnprocessableEntity, 1))

	spec := newSpec("uid-1", withManagedCertificate("web.example.com"))

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err, "resource_in_use on a superseded certificate does not fail the reconcile")
	assert.True(t, certificateExists(h, old))
	require.Len(t, result.CertificatesInUse, 1)
	assert.Equal(t, "web.shop-old", result.CertificatesInUse[0].Name)

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.False(t, certificateExists(h, old), "the certificate was not deleted on the next reconcile")
}

func TestManagedCertificatesAreDeletedOnceTheSpecAsksForNoDomains(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	uploaded := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	managedID := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(managedID))
	id := h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpsService("web-cert"))))
	require.NoError(t, err)
	assert.False(t, certificateExists(h, managedID), "the managed certificate no listener uses was kept")
	assert.True(t, certificateExists(h, uploaded))

	services := h.balancer(t, id).Services
	i := slices.IndexFunc(services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 443 })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, []int64{uploaded}, services[i].HTTP.Certificates, "the listener moved before the certificate went")
}

func TestPendingManagedCertificateIsDeletedOnceTheSpecAsksForNoDomains(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	pending := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "pending", "web.example.com"))
	other := h.fake.AddCertificate(managed("uid-1", "web.shop-other", "pending", "shop.example.com"))
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)
	assert.False(t, certificateExists(h, pending))
	assert.False(t, certificateExists(h, other), "the reconcile stopped after the first leftover")
}

func TestManagedCertificateAListenerOfTheServiceStillNamesIsKept(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	named := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(named))
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpsService("web.shop-cert"))))
	require.NoError(t, err)
	assert.Empty(t, deletedCertificates(h))
}

// No listener uses a certificate that is still being issued, and the spec
// asks for its domains, so it stays.
func TestPendingManagedCertificateTheSpecAsksForIsKept(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	pending := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "pending", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)
	assert.Empty(t, deletedCertificates(h))
	assert.True(t, certificateExists(h, pending))
	assert.Len(t, h.fake.Certificates(), 1, "the pending certificate was not found, so another was created")
}

func TestManagedCertificateAListenerTakesInTheSameReconcileIsKept(t *testing.T) {
	t.Parallel()

	for name, updated := range map[string]bool{"updated listener": true, "added listener": false} {
		h := newHarness(t)
		uploaded := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
		named := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
		seed := owned("uid-1", targetsOf(nodes...)...)

		if updated {
			seed.Services = append(seed.Services, httpsSchema(uploaded))
		}

		h.fake.AddBalancer(seed)

		result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpsService("web.shop-cert"))))
		require.NoError(t, err, name)
		assert.Empty(t, deletedCertificates(h), name)
		assert.Empty(t, result.CertificatesInUse, name)
		assert.True(t, certificateExists(h, named), name)
	}
}

func TestReleaseFailsWhenAManagedCertificateCannotBeDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.Fail(fault(http.MethodDelete, certificatePath(certificate), "forbidden", http.StatusForbidden, 1))

	err := h.release(t, "uid-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden")

	require.NoError(t, h.release(t, "uid-1"), "the next release deletes it")
	assert.False(t, certificateExists(h, certificate))
}

func TestReleaseKeepsAManagedCertificateAnotherBalancerUsesAndSucceeds(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	shared := h.fake.AddCertificate(managed("uid-1", "web.shop-shared", "completed", "shared.example.com"))
	free := h.fake.AddCertificate(managed("uid-1", "web.shop-free", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1"))
	other := otherBalancer(h, shared)

	result, err := h.client.Release(t.Context(), "uid-1", nil)
	require.NoError(t, err, "a certificate in use elsewhere does not fail the release")
	assert.Equal(t, []string{certificatePath(free)}, deletedCertificates(h))
	assert.True(t, certificateExists(h, shared))
	assert.Equal(t, []hetzner.CertificateInUse{{Name: "web.shop-shared", UsedBy: []string{"load_balancer " + strconv.FormatInt(other, 10)}}},
		result.CertificatesInUse)
}

func TestReleaseKeepsAManagedCertificateHetznerReportsInUseAndSucceeds(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	busy := h.fake.AddCertificate(managed("uid-1", "web.shop-busy", "completed", "busy.example.com"))
	free := h.fake.AddCertificate(managed("uid-1", "web.shop-free", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fault(http.MethodDelete, certificatePath(busy), "resource_in_use", http.StatusUnprocessableEntity, 0))

	result, err := h.client.Release(t.Context(), "uid-1", nil)
	require.NoError(t, err)
	assert.True(t, certificateExists(h, busy))
	assert.False(t, certificateExists(h, free), "a certificate in use stopped the release of the others")
	assert.Equal(t, []hetzner.CertificateInUse{{Name: "web.shop-busy"}}, result.CertificatesInUse,
		"Hetzner's answer names no user")
}

// A spec may list a listener on port 80 next to the redirect that will
// take the port: the listener serves port 80 until the redirect can be
// turned on.
func TestRedirectNextToAListenerOnPort80IsAccepted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{httpsSchema(certificate), serviceSchema(tcpService(80, 30080))}
	h.fake.AddBalancer(seed)

	redirect := httpsService("web-cert")
	redirect.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), redirect)))
	require.NoError(t, err)
	assert.Equal(t, []string{"delete_service", "update_service"}, commands(h.fake.Journal()),
		"a redirect that can be turned on takes port 80 from the listener")

	services := h.only(t).Services
	require.Len(t, services, 1)
	assert.True(t, services[0].HTTP.RedirectHTTP)
}

func TestPort80ListenerOfTheSpecServesItsCurrentNodePortWhileTheRedirectWaits(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, serviceSchema(tcpService(443, 30443)))
	h.fake.AddBalancer(seed)

	redirect := httpsService()
	redirect.HTTP.RedirectHTTP = true
	spec := newSpec("uid-1", withServices(tcpService(80, 30081), redirect), func(s *hetzner.Spec) {
		s.ManagedCertificateDomains = []string{"web.example.com"}
	})

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	require.True(t, result.CertificatePending)
	assert.Empty(t, requestsTo(h, "/actions/delete_service"), "the listener on port 80 went while the redirect waits")

	services := h.only(t).Services
	i := slices.IndexFunc(services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 80 })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, 30081, services[i].DestinationPort, "port 80 kept the node port the service no longer has")

	certificates := h.fake.Certificates()
	require.Len(t, certificates, 1)
	require.NoError(t, h.fake.SetCertificateIssuance(certificates[0].ID, "completed"))
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.Equal(t, []string{"delete_service", "update_service"}, commands(h.fake.Journal()))

	services = h.only(t).Services
	require.Len(t, services, 1)
	assert.True(t, services[0].HTTP.RedirectHTTP)
}

// Without a listener on port 80 the service gave its node port up, and
// Kubernetes may hand it to another service, whose traffic would then
// reach this balancer's port 80.
func TestPort80WithoutAListenerInTheSpecIsDeletedAtOnceWhileTheRedirectWaits(t *testing.T) {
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
	assert.Equal(t, []string{"POST /certificates", "delete_service"}, commands(h.fake.Journal()))

	certificates := h.fake.Certificates()
	require.Len(t, certificates, 1)
	require.NoError(t, h.fake.SetCertificateIssuance(certificates[0].ID, "completed"))
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.Equal(t, []string{"update_service"}, commands(h.fake.Journal()), "the redirect is turned on once the certificate is issued")

	services := h.only(t).Services
	require.Len(t, services, 1)
	assert.True(t, services[0].HTTP.RedirectHTTP)
}

func TestRedirectingServiceThatListensOnPort80ItselfIsRejected(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	redirect := httpsService("web-cert")
	redirect.ListenPort = 80
	redirect.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(redirect)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "port 80")
	assert.Empty(t, h.fake.Journal())
}

func TestPort80ListenerIsNotAddedAgainWhileTheRedirectHoldsThePort(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	redirecting := httpsSchema(certificate)
	redirecting.HTTP.RedirectHTTP = true

	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{redirecting}
	h.fake.AddBalancer(seed)

	redirect := httpsService("web-cert")
	redirect.HTTP.RedirectHTTP = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), redirect)))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations(), "the listener on port 80 came back while the redirect holds the port")
}

func TestPort80ListenerNextToAnHTTPSServiceThatDoesNotRedirectIsKept(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, httpsSchema(certificate))
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpsService("web-cert"))))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
}

// The redirect that held port 80 goes in this reconcile, so the listener
// of the spec takes the port at once while the new redirect waits.
func TestPort80ListenerServesThePortOnceTheOldRedirectGoesWhileTheNewOneWaits(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
	redirecting := httpsSchema(certificate)
	redirecting.HTTP.RedirectHTTP = true
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = []schema.LoadBalancerService{redirecting}
	id := h.fake.AddBalancer(seed)

	moved := httpsService()
	moved.ListenPort, moved.DestinationPort, moved.HealthCheck.Port = 8443, 30444, 30444
	moved.HTTP.RedirectHTTP = true

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Services = []hetzner.Service{tcpService(80, 30080), moved}
		s.ManagedCertificateDomains = []string{"web.example.com"}
	}))
	require.NoError(t, err)
	assert.True(t, result.CertificatePending)

	services := h.balancer(t, id).Services
	ports := make([]int, 0, len(services))

	for _, svc := range services {
		ports = append(ports, svc.ListenPort)
	}

	assert.Equal(t, []int{80}, ports)
}

// While the managed certificate for new domains is issued, an https
// service of the balancer keeps the one it has, so a redirect on it can be
// on, or be turned on, and takes port 80 from the listener of the spec.
func TestRedirectOnTheCurrentCertificatesTakesPort80WhileTheNewManagedOneIsIssued(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		redirecting bool
		commands    []string
	}{
		"redirect already on": {true, []string{"POST /certificates"}},
		"redirect turned on":  {false, []string{"POST /certificates", "delete_service", "update_service"}},
	} {
		h := newHarness(t)
		old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
		https := httpsSchema(old)
		https.HTTP.RedirectHTTP = tc.redirecting
		seed := owned("uid-1", targetsOf(nodes...)...)
		seed.Services = []schema.LoadBalancerService{https}

		if !tc.redirecting {
			seed.Services = append(seed.Services, serviceSchema(tcpService(80, 30080)))
		}

		h.fake.AddBalancer(seed)

		redirect := httpsService()
		redirect.HTTP.RedirectHTTP = true
		spec := newSpec("uid-1", withServices(tcpService(80, 30080), redirect), func(s *hetzner.Spec) {
			s.ManagedCertificateDomains = []string{"web.example.com"}
		})

		result, err := h.client.Reconcile(t.Context(), spec)
		require.NoError(t, err, name)
		assert.True(t, result.CertificatePending, name)
		assert.Equal(t, tc.commands, commands(h.fake.Journal()), name)
		assert.True(t, certificateExists(h, old), "%s: the certificate the redirect still uses was deleted", name)
	}
}

// Hetzner deletes a balancer through an action, and its certificates are
// free only once that action is done.
func TestReleaseWaitsForTheBalancersToGoBeforeItListsTheCertificates(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.KeepActionsRunning(1)

	require.NoError(t, h.release(t, "uid-1"))

	journal := h.fake.Journal()
	poll := slices.IndexFunc(journal, func(r fakehcloud.Request) bool { return r.Method == http.MethodGet && r.Path == "/actions" })
	list := slices.IndexFunc(journal, func(r fakehcloud.Request) bool { return r.Method == http.MethodGet && r.Path == "/certificates" })
	require.GreaterOrEqual(t, poll, 0, "the deletion of the balancer was not waited for")
	require.GreaterOrEqual(t, list, 0)
	assert.Less(t, poll, list)
}

func TestReleaseThatCannotListTheBalancersFailsAndKeepsTheCertificates(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	certificate := h.fake.AddCertificate(managed("uid-1", "web.shop-cert", "completed", "web.example.com"))
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fault(http.MethodGet, "/load_balancers", "forbidden", http.StatusForbidden, 0))

	err := h.release(t, "uid-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden")
	assert.True(t, certificateExists(h, certificate))
	assert.Empty(t, h.fake.Mutations())
}

// Hetzner gives every answer a correlation ID of its own; the reason of a
// refusal leaves it out, so that the same refusal gives the same reason.
func TestRefusedManagedCertificateGivesTheSameReasonEveryTime(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		seed  *schema.Certificate
		match func(fakehcloud.Request) bool
		says  string
	}{
		"create": {nil, fakehcloud.Call(http.MethodPost, "/certificates"), `creating certificate "web.shop-`},
		"retry of a failed issuance": {
			managed("uid-1", "web.shop-cert", "failed", "web.example.com"), fakehcloud.Call(http.MethodPost, "/actions/retry"), `retrying the issuance of certificate "web.shop-cert" was refused`,
		},
	} {
		h := newHarness(t)
		if tc.seed != nil {
			h.fake.AddCertificate(tc.seed)
		}

		h.fake.AddBalancer(owned("uid-1"))
		h.fake.Fail(fakehcloud.Fault{Match: tc.match, Status: http.StatusUnprocessableEntity, Code: "resource_limit_exceeded"})

		reasons := make([]string, 0, 2)

		for range 2 {
			result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate("web.example.com")))
			require.NoError(t, err, name)

			reasons = append(reasons, result.CertificateFailed)
		}

		assert.Contains(t, reasons[0], "resource_limit_exceeded", name)
		assert.Contains(t, reasons[0], tc.says, name)
		assert.Equal(t, reasons[0], reasons[1], name)
	}
}

// addressesOf lists every address of the balancers the fake holds,
// public and private, sorted.
func addressesOf(h *harness) []string {
	var addresses []string

	for _, balancer := range h.fake.Balancers() {
		if balancer.PublicNet.IPv4.IP != "" {
			addresses = append(addresses, balancer.PublicNet.IPv4.IP)
		}

		if balancer.PublicNet.IPv6.IP != "" {
			addresses = append(addresses, balancer.PublicNet.IPv6.IP)
		}

		for _, private := range balancer.PrivateNet {
			addresses = append(addresses, private.IP)
		}
	}

	slices.Sort(addresses)

	return addresses
}

func TestReleaseHandsEveryAddressToTheHookBeforeAnyDelete(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1"))

	private := owned("uid-1")
	private.Name = "web"
	private.PrivateNet = []schema.LoadBalancerPrivateNet{
		{Network: h.fake.AddNetwork("private"), IP: "10.0.0.5"},
		{Network: h.fake.AddNetwork("backup"), IP: "10.1.0.5"},
	}
	h.fake.AddBalancer(private)

	want := addressesOf(h)
	require.Subset(t, want, []string{"10.0.0.5", "10.1.0.5"})

	var handed []string

	_, err := h.client.Release(t.Context(), "uid-1", func(addresses []string) error {
		require.Empty(t, h.fake.Mutations(), "a balancer was deleted before the hook")

		handed = slices.Sorted(slices.Values(addresses))

		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, want, handed)
	assert.Empty(t, h.fake.Balancers())
}

func TestReleaseWhoseHookFailsDeletesNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1"))
	before := h.fake.Balancers()

	_, err := h.client.Release(t.Context(), "uid-1", func([]string) error { return errors.New("status patch refused") })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "status patch refused")
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, before, h.fake.Balancers())
}

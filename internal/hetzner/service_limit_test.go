package hetzner_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

const managedDomain = "web.example.com"

// onPorts returns a TCP service for each port, sent to the port 30000
// above it.
func onPorts(ports ...int) []hetzner.Service {
	services := make([]hetzner.Service, 0, len(ports))
	for _, port := range ports {
		services = append(services, tcpService(port, 30000+port))
	}

	return services
}

// redirecting returns services on ports as a spec that redirects HTTP to
// HTTPS has them: plain HTTP on port 80, a redirect on port 443 and HTTPS
// elsewhere.
func redirecting(certificates []string, ports ...int) []hetzner.Service {
	services := make([]hetzner.Service, 0, len(ports))

	for _, port := range ports {
		svc := httpsService(certificates...)
		svc.ListenPort, svc.DestinationPort = port, 30000+port
		svc.HTTP.RedirectHTTP = port == 443

		if port == 80 {
			svc = tcpService(port, 30000+port)
			svc.Protocol = hetzner.ServiceHTTP
		}

		services = append(services, svc)
	}

	return services
}

func balancerOn(lbType string, ports ...int) *schema.LoadBalancer {
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.LoadBalancerType = schema.LoadBalancerType{Name: lbType}
	seed.Services = nil

	for _, svc := range onPorts(ports...) {
		seed.Services = append(seed.Services, serviceSchema(svc))
	}

	return seed
}

func portsOf(balancer *schema.LoadBalancer) []int {
	ports := make([]int, 0, len(balancer.Services))
	for i := range balancer.Services {
		ports = append(ports, balancer.Services[i].ListenPort)
	}

	slices.Sort(ports)

	return ports
}

func ofType(lbType string) func(*hetzner.Spec) {
	return func(s *hetzner.Spec) { s.Type = lbType }
}

func TestServicesPastTheLimitOfTheTypeAreLeftOutInTheOrderOfTheSpec(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	spec := newSpec("uid-1", withServices(onPorts(86, 81, 85, 82, 84, 83, 80)...))

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, []int{81, 82, 84, 85, 86}, portsOf(&balancer))
	assert.Equal(t, []int{83, 80}, result.ServicesDropped)
	assert.Equal(t, 5, result.MaxServices)
	assert.Equal(t, nodes, ipTargets(&balancer), "the balancer went without targets")
	assert.NotEmpty(t, result.Balancer.IPv4)

	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations(), "another reconcile chose other ports")
}

func TestHetznerIsNeverAskedForAServicePastTheLimit(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		have     []int
		commands []string
	}{
		"on an empty balancer": {
			commands: []string{"add_service", "add_service", "add_service", "add_service", "add_service"},
		},
		"on a full balancer that serves another port": {
			have:     []int{81, 82, 83, 84, 86},
			commands: []string{"delete_service", "add_service"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.fake.AddBalancer(balancerOn("lb11", tt.have...))

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(onPorts(81, 82, 83, 84, 85, 86)...)))
			require.NoError(t, err)
			assert.Equal(t, tt.commands, commands(h.fake.Journal()))
		})
	}
}

func TestAsManyServicesAsTheTypeHoldsLeaveNoneOut(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(onPorts(81, 82, 83, 84, 85)...)))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, []int{81, 82, 83, 84, 85}, portsOf(&balancer))
	assert.Empty(t, result.ServicesDropped)
}

func TestServiceLimitIsTheOneOfTheWantedTypeNotOfTheCurrentOne(t *testing.T) {
	t.Parallel()

	six := []int{81, 82, 83, 84, 85, 86}

	for name, tt := range map[string]struct {
		current, wanted string
		have, want      []int
		dropped         []int
		commands        []string
	}{
		"a larger type makes room": {
			current: "lb11", wanted: "lb21", have: six[:5], want: six,
			commands: []string{"change_type", "add_service"},
		},
		"a smaller type leaves ports out": {
			current: "lb21", wanted: "lb11", have: six, want: six[:5], dropped: six[5:],
			commands: []string{"delete_service", "change_type"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			id := h.fake.AddBalancer(balancerOn(tt.current, tt.have...))

			result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", ofType(tt.wanted), withServices(onPorts(six...)...)))
			require.NoError(t, err)

			balancer := h.balancer(t, id)
			assert.Equal(t, tt.want, portsOf(&balancer))
			assert.Equal(t, tt.wanted, balancer.LoadBalancerType.Name)
			assert.Equal(t, tt.dropped, result.ServicesDropped)
			assert.Equal(t, tt.commands, commands(h.fake.Journal()))
		})
	}
}

func TestPort80NextToARedirectTakesNoPlaceInTheServiceLimit(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})

	result, err := h.client.Reconcile(t.Context(),
		newSpec("uid-1", withServices(redirecting([]string{"web-cert"}, 80, 443, 8441, 8442, 8443, 8444)...)))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, []int{443, 8441, 8442, 8443, 8444}, portsOf(&balancer))
	assert.Empty(t, result.ServicesDropped, "port 80, which the redirect serves, or a port it displaced was left out")
}

// Were the redirect left out, port 80 would serve plain HTTP for a service
// that asks for HTTPS.
func TestRedirectKeepsItsPlaceWhateverItsOrder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})

	result, err := h.client.Reconcile(t.Context(),
		newSpec("uid-1", withServices(redirecting([]string{"web-cert"}, 80, 8441, 8442, 8443, 8444, 8445, 443)...)))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, []int{443, 8441, 8442, 8443, 8444}, portsOf(&balancer))
	assert.Equal(t, []int{8445}, result.ServicesDropped)

	i := slices.IndexFunc(balancer.Services, func(svc schema.LoadBalancerService) bool { return svc.ListenPort == 443 })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, balancer.Services[i].HTTP.RedirectHTTP)
}

func TestPort80IsNotAddedToAFullBalancerWhileTheRedirectWaits(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := balancerOn("lb11", 443, 8441, 8442, 8443, 8444)
	seed.Targets = nil
	id := h.fake.AddBalancer(seed)
	spec := newSpec("uid-1", withManagedCertificate(managedDomain), withServices(redirecting(nil, 80, 443, 8441, 8442, 8443, 8444)...))

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	require.True(t, result.CertificatePending)

	balancer := h.balancer(t, id)
	assert.Equal(t, []int{443, 8441, 8442, 8443, 8444}, portsOf(&balancer))
	assert.Equal(t, nodes, ipTargets(&balancer), "the targets waited for the certificate")
	assert.Empty(t, result.ServicesDropped)
}

// The ports next to the redirect need no certificate, so they are added
// while it waits.
func TestPort80TakesOnlyAPlaceLeftOverWhileTheRedirectWaits(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		have, plain []int
		want        []int
		commands    []string
	}{
		"every place is needed": {
			have: []int{443}, plain: []int{81, 82, 83, 84}, want: []int{81, 82, 83, 84, 443},
			commands: []string{"add_service", "add_service", "add_service", "add_service"},
		},
		"one place is free": {
			have: []int{443, 81, 82, 83}, plain: []int{81, 82, 83, 84}, want: []int{81, 82, 83, 84, 443},
			commands: []string{"add_service"},
		},
		"the balancer is full": {
			have: []int{443, 81, 82, 83, 84}, plain: []int{81, 82, 83, 84}, want: []int{81, 82, 83, 84, 443},
			commands: []string{},
		},
		"a place is left over": {
			have: []int{443}, plain: []int{81, 82, 83}, want: []int{80, 81, 82, 83, 443},
			commands: []string{"add_service", "add_service", "add_service", "add_service"},
		},
	} {
		redirect := redirecting(nil, 443)
		for order, services := range map[string][]hetzner.Service{
			"port 80 first": slices.Concat(onPorts(80), redirect, onPorts(tt.plain...)),
			"port 80 last":  slices.Concat(redirect, onPorts(tt.plain...), onPorts(80)),
		} {
			t.Run(name+", "+order, func(t *testing.T) {
				t.Parallel()

				h := newHarness(t)
				id := h.fake.AddBalancer(balancerOn("lb11", tt.have...))

				result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withManagedCertificate(managedDomain), withServices(services...)))
				require.NoError(t, err)
				require.True(t, result.CertificatePending)

				balancer := h.balancer(t, id)
				assert.Equal(t, tt.want, portsOf(&balancer))
				assert.Equal(t, tt.commands, slices.DeleteFunc(commands(h.fake.Journal()), func(c string) bool { return c != "add_service" }))
			})
		}
	}
}

func TestPort80GetsTheLastPlaceOfABalancer(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		have, want []int
		edits      []func(*hetzner.Spec)
	}{
		"without a redirect": {
			have:  []int{81, 82, 83, 84},
			want:  []int{80, 81, 82, 83, 84},
			edits: []func(*hetzner.Spec){withServices(onPorts(80, 81, 82, 83, 84)...)},
		},
		"while the redirect waits": {
			have: []int{443, 8441, 8442, 8443},
			want: []int{80, 443, 8441, 8442, 8443},
			edits: []func(*hetzner.Spec){
				withManagedCertificate(managedDomain), withServices(redirecting(nil, 80, 443, 8441, 8442, 8443, 8444)...),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			id := h.fake.AddBalancer(balancerOn("lb11", tt.have...))

			result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", tt.edits...))
			require.NoError(t, err)

			balancer := h.balancer(t, id)
			assert.Equal(t, tt.want, portsOf(&balancer))
			assert.Empty(t, result.ServicesDropped)
		})
	}
}

func TestTypeThatHoldsFewerServicesIsSetAfterTheExtraOnesAreDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(balancerOn("lb21", 81, 82, 83, 84, 85, 86))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", ofType("lb11"), withServices(onPorts(81, 82, 83, 87)...)))
	require.NoError(t, err)

	assert.Equal(t, []string{"delete_service", "delete_service", "delete_service", "change_type", "add_service"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.Equal(t, "lb11", balancer.LoadBalancerType.Name)
	assert.Equal(t, []int{81, 82, 83, 87}, portsOf(&balancer))
}

func TestTypeThatHoldsEveryServiceOfTheBalancerIsSetFirst(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(balancerOn("lb21", 81, 82, 83, 84, 85))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", ofType("lb11"), withServices(onPorts(81, 82, 83, 84)...)))
	require.NoError(t, err)
	assert.Equal(t, []string{"change_type", "delete_service"}, commands(h.fake.Journal()))
}

func TestPort80GivesItsPlaceUpToASmallerTypeWhileTheRedirectWaits(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		have, want []int
	}{
		"its place is needed":     {have: []int{80, 443, 8441, 8442, 8443, 8444}, want: []int{443, 8441, 8442, 8443, 8444}},
		"its place is not needed": {have: []int{80, 443, 8441, 8442, 8443, 9000}, want: []int{80, 443, 8441, 8442, 8443}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			id := h.fake.AddBalancer(balancerOn("lb21", tt.have...))

			result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", ofType("lb11"), withManagedCertificate(managedDomain),
				withServices(redirecting(nil, 80, 443, 8441, 8442, 8443, 8444)...)))
			require.NoError(t, err)
			require.True(t, result.CertificatePending)

			balancer := h.balancer(t, id)
			assert.Equal(t, "lb11", balancer.LoadBalancerType.Name)
			assert.Equal(t, tt.want, portsOf(&balancer))
			assert.NotContains(t, commands(h.fake.Journal()), "add_service", "port 80 was deleted and added again")
		})
	}
}

func TestPortsLeftOutAreReportedWhenALaterStepFails(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.Fail(fault(http.MethodPost, "/actions/add_service", "forbidden", http.StatusForbidden, 0))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(onPorts(81, 82, 83, 84, 85, 86)...)))
	require.Error(t, err)
	assert.NotEmpty(t, result.Balancer.IPv4)
	assert.Equal(t, []int{86}, result.ServicesDropped)
	assert.Equal(t, 5, result.MaxServices)
}

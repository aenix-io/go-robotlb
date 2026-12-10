package hetzner_test

import (
	json "encoding/json/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

var nodes = []string{"198.51.100.1", "198.51.100.2"}

func withNetwork(name, ip string) func(*hetzner.Spec) {
	return func(s *hetzner.Spec) {
		s.Network = name
		s.PrivateIP = ip
	}
}

func TestAlgorithmAndTypeChangesAreApplied(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Algorithm.Type = "round_robin"
	id := h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb21" }))
	require.NoError(t, err)

	assert.Equal(t, []string{"change_algorithm", "change_type"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.Equal(t, "least_connections", balancer.Algorithm.Type)
	assert.Equal(t, "lb21", balancer.LoadBalancerType.Name)
}

// Hetzner refuses a type that holds fewer targets than the balancer has.
func TestTypeDowngradeRemovesUnplannedIPTargetsFirstAndAddsMissingOnesAfter(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	id := h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1", "198.51.100.2", "198.51.100.4", "198.51.100.5", "192.0.2.10")...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Type = "lb-tiny"
		s.Targets = []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"}
	}))
	require.NoError(t, err)

	assert.Equal(t, []string{"remove_target", "remove_target", "remove_target", "change_type", "add_target"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.Equal(t, "lb-tiny", balancer.LoadBalancerType.Name)
	assert.Equal(t, []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"}, ipTargets(&balancer))
	assert.Zero(t, result.TargetsRefused)
}

func TestTypeDowngradeBelowTheServerAndLabelSelectorTargetsFailsWithHetznersErrorAndKeepsThem(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	kept := []schema.LoadBalancerTarget{
		fakehcloud.ServerTarget(41),
		fakehcloud.ServerTarget(42),
		fakehcloud.ServerTarget(43),
		fakehcloud.LabelSelectorTarget("role=edge"),
	}
	id := h.fake.AddBalancer(owned("uid-1", append(slices.Clone(kept), fakehcloud.IPTarget("192.0.2.10"))...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb-tiny" }))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_load_balancer_type")

	balancer := h.balancer(t, id)
	assert.Equal(t, "lb11", balancer.LoadBalancerType.Name)
	assert.Equal(t, kept, balancer.Targets)

	for _, request := range h.fake.Mutations() {
		assert.NotContains(t, request.Body, `"server"`)
		assert.NotContains(t, request.Body, `"label_selector"`)
	}
}

func TestBalancerIsAttachedToTheWantedNetworkWithTheRequestedIP(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "10.0.0.5")))
	require.NoError(t, err)

	assert.Equal(t, []string{"attach_to_network"}, commands(h.fake.Journal()))
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.5"}}, h.balancer(t, id).PrivateNet)
}

func TestBalancerIsAttachedWithAnAddressHetznerPicksWhenNoIPIsRequested(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetwork("private")
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))
	require.NoError(t, err)

	mutations := h.fake.Mutations()
	require.Len(t, mutations, 1)

	var body schema.LoadBalancerActionAttachToNetworkRequest
	require.NoError(t, json.Unmarshal([]byte(mutations[0].Body), &body))
	assert.Nil(t, body.IP)
}

func TestBalancerIsDetachedFromEveryNetworkThatIsNotWanted(t *testing.T) {
	t.Parallel()

	for _, wanted := range []string{"", "kept"} {
		t.Run("wanted "+wanted, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			gone := h.fake.AddNetwork("gone")
			kept := h.fake.AddNetwork("kept")
			seed := owned("uid-1", targetsOf(nodes...)...)
			seed.PrivateNet = []schema.LoadBalancerPrivateNet{{Network: gone, IP: "10.0.0.7"}, {Network: kept, IP: "10.1.0.7"}}
			id := h.fake.AddBalancer(seed)

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork(wanted, "")))
			require.NoError(t, err)

			want := []schema.LoadBalancerPrivateNet{}
			if wanted != "" {
				want = append(want, schema.LoadBalancerPrivateNet{Network: kept, IP: "10.1.0.7"})
			}

			assert.ElementsMatch(t, want, h.balancer(t, id).PrivateNet)
			assert.NotContains(t, commands(h.fake.Journal()), "attach_to_network")
		})
	}
}

func TestBalancerAttachedWithAnotherIPIsAttachedAgainOnceTheDetachFinished(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.PrivateNet = []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}}
	id := h.fake.AddBalancer(seed)
	h.fake.KeepActionsRunning(1)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "10.0.0.5")))
	require.NoError(t, err)

	journal := calls(h.fake.Journal())
	detach := slices.Index(journal, "POST "+balancerPath(id)+"/actions/detach_from_network")
	attach := slices.Index(journal, "POST "+balancerPath(id)+"/actions/attach_to_network")

	require.GreaterOrEqual(t, detach, 0, journal)
	require.Greater(t, attach, detach, journal)
	assert.Contains(t, journal[detach+1:attach], "GET /actions", "the detach action is polled before the attach")
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.5"}}, h.balancer(t, id).PrivateNet)
}

func TestNetworkThatIsMissingOrAmbiguousIsAnErrorNamingIt(t *testing.T) {
	t.Parallel()

	for copies := range 3 {
		if copies == 1 {
			continue
		}

		h := newHarness(t)
		for range copies {
			h.fake.AddNetwork("private")
		}

		h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))

		require.Error(t, err, "%d networks named private", copies)
		assert.Contains(t, err.Error(), `"private"`)
		assert.Empty(t, h.fake.Mutations())
	}
}

// An address that never matches the attached one would detach and attach
// the balancer on every reconcile.
func TestPrivateIPThatIsNotAnAddressIsAnErrorBeforeAnyChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetwork("private")
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "10.0.0.300")))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "10.0.0.300")
	assert.Empty(t, h.fake.Mutations())
}

func TestPrivateIPWithoutANetworkIsIgnored(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("", "10.0.0.5")))
	require.NoError(t, err)

	assert.Empty(t, h.fake.Mutations())
}

func TestWantedNetworkAttachedWithTheRequestedIPIsNeverDetached(t *testing.T) {
	t.Parallel()

	for _, requested := range []string{"10.0.0.9", ""} {
		h := newHarness(t)
		network := h.fake.AddNetwork("private")
		seed := owned("uid-1", targetsOf(nodes...)...)
		seed.PrivateNet = []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}}
		h.fake.AddBalancer(seed)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", requested)))
		require.NoError(t, err)

		assert.Empty(t, h.fake.Mutations(), "requested IP %q", requested)
	}
}

func TestBalancerThatAlreadyMatchesGetsNoMutatingCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetworkInZones("private", "eu-central")

	proxied := httpChecked(443, 30443, 31000)
	proxied.ProxyProtocol = true
	spec := newSpec("uid-1", withNetwork("private", "10.0.0.5"), func(s *hetzner.Spec) {
		s.Type = "lb21"
		s.Algorithm = hetzner.AlgorithmRoundRobin
		s.Services = []hetzner.Service{tcpService(80, 30080), proxied}
	})

	_, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)

	assert.Empty(t, calls(h.fake.Mutations()))
}

func TestSettingsConvergeInTheOrderAlgorithmTypeNetworkServicesTargets(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetwork("private")
	seed := owned("uid-1", targetsOf("192.0.2.10")...)
	seed.Algorithm.Type = "round_robin"
	seed.Services = []schema.LoadBalancerService{serviceSchema(tcpService(443, 30443))}
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", ""), func(s *hetzner.Spec) { s.Type = "lb21" }))
	require.NoError(t, err)

	step := map[string]int{
		"change_algorithm": 0, "change_type": 1, "attach_to_network": 2, "detach_from_network": 2,
		"add_service": 3, "update_service": 3, "delete_service": 3, "add_target": 4, "remove_target": 4,
	}
	got := commands(h.fake.Journal())
	steps := make([]int, 0, len(got))

	for _, command := range got {
		require.Contains(t, step, command)
		steps = append(steps, step[command])
	}

	assert.True(t, slices.IsSorted(steps), "%v", got)
	assert.Equal(t, []int{0, 1, 2, 3, 4}, slices.Compact(slices.Clone(steps)), "%v", got)
}

func TestTwoServicesOnOneListenPortAreAnErrorBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Services = []hetzner.Service{tcpService(80, 30080), tcpService(443, 30443), tcpService(80, 30081)}
	}))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "port 80")
	assert.Empty(t, h.fake.Journal())
}

func TestMissingServicesAreAddedWithTheirHealthChecks(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = nil
	id := h.fake.AddBalancer(seed)

	proxied := httpChecked(443, 30443, 31000)
	proxied.ProxyProtocol = true

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Services = []hetzner.Service{tcpService(80, 30080), proxied}
	}))
	require.NoError(t, err)

	assert.ElementsMatch(t,
		[]schema.LoadBalancerService{serviceSchema(tcpService(80, 30080)), serviceSchema(proxied)},
		h.balancer(t, id).Services)
}

func TestServiceOnAWantedPortThatDiffersIsUpdatedNeverDeletedOrAddedAgain(t *testing.T) {
	t.Parallel()

	httpCheck := httpChecked(80, 30080, 31000)
	proxied := tcpService(80, 30080)
	proxied.ProxyProtocol = true

	for name, tc := range map[string]struct {
		wanted hetzner.Service
		edit   func(*schema.LoadBalancerService)
	}{
		"destination port":  {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.DestinationPort = 30081 }},
		"proxy protocol on": {proxied, func(s *schema.LoadBalancerService) { s.Proxyprotocol = false }},
		"service protocol":  {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.Protocol = "http" }},
		"check protocol":    {httpCheck, func(s *schema.LoadBalancerService) { s.HealthCheck.Protocol = "tcp"; s.HealthCheck.HTTP = nil }},
		"check port":        {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.HealthCheck.Port = 30090 }},
		"check interval":    {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.HealthCheck.Interval = 20 }},
		"check timeout":     {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.HealthCheck.Timeout = 5 }},
		"check retries":     {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.HealthCheck.Retries = 5 }},
		"check path":        {httpCheck, func(s *schema.LoadBalancerService) { s.HealthCheck.HTTP.Path = "/" }},
		"tcp check to http": {tcpService(80, 30080), func(s *schema.LoadBalancerService) {
			s.HealthCheck.Protocol = "http"
			s.HealthCheck.HTTP = &schema.LoadBalancerServiceHealthCheckHTTP{Path: "/"}
		}},
		"proxy protocol off": {tcpService(80, 30080), func(s *schema.LoadBalancerService) { s.Proxyprotocol = true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			existing := serviceSchema(tc.wanted)
			tc.edit(&existing)
			seed := owned("uid-1", targetsOf(nodes...)...)
			seed.Services = []schema.LoadBalancerService{existing}
			id := h.fake.AddBalancer(seed)

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
				s.Services = []hetzner.Service{tc.wanted}
			}))
			require.NoError(t, err)

			assert.Equal(t, []string{"update_service"}, commands(h.fake.Journal()))
			assert.Equal(t, []schema.LoadBalancerService{serviceSchema(tc.wanted)}, h.balancer(t, id).Services)
		})
	}
}

func TestServicesOnUnwantedPortsAreDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = append(seed.Services, serviceSchema(tcpService(8080, 30808)), serviceSchema(tcpService(8443, 30843)))
	id := h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, []string{"delete_service", "delete_service"}, commands(h.fake.Journal()))
	assert.Equal(t, []schema.LoadBalancerService{serviceSchema(tcpService(80, 30080))}, h.balancer(t, id).Services)
}

func TestIPTargetsNotPlannedAreRemovedAndMissingOnesAdded(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1", "192.0.2.10")...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	balancer := h.balancer(t, id)
	assert.Equal(t, nodes, ipTargets(&balancer))
	assert.Zero(t, result.TargetsRefused)
}

func TestServerAndLabelSelectorTargetsAreNeverRemoved(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	server := fakehcloud.ServerTarget(42)
	selector := fakehcloud.LabelSelectorTarget("role=edge")
	id := h.fake.AddBalancer(owned("uid-1", server, selector, fakehcloud.IPTarget("192.0.2.10")))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Targets = nil }))
	require.NoError(t, err)

	assert.Equal(t, []schema.LoadBalancerTarget{server, selector}, h.balancer(t, id).Targets)

	for _, request := range h.fake.Mutations() {
		assert.NotContains(t, request.Body, `"server"`)
		assert.NotContains(t, request.Body, `"label_selector"`)
	}
}

func TestTargetsAreSortedDeduplicatedAndCutToTheLimitOfTheWantedType(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	id := h.fake.AddBalancer(owned("uid-1"))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Type = "lb-tiny"
		s.Targets = []string{"198.51.100.9", "198.51.100.10", "198.51.100.2", "198.51.100.10", "198.51.100.1"}
	}))
	require.NoError(t, err)

	balancer := h.balancer(t, id)
	assert.Equal(t, []string{"198.51.100.1", "198.51.100.10", "198.51.100.2"}, ipTargets(&balancer))
	assert.Zero(t, result.TargetsRefused)
	assert.Equal(t, 1, result.TargetsDropped, "four distinct addresses for three places")

	for _, request := range h.fake.Mutations() {
		assert.NotContains(t, request.Body, "198.51.100.9", "a target past the limit is never sent")
	}
}

// A balancer type's limit holds every target, the ones this controller
// does not manage included.
func TestServerAndLabelSelectorTargetsCountAgainstTheLimit(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	seed := owned("uid-1", fakehcloud.ServerTarget(42))
	seed.LoadBalancerType = schema.LoadBalancerType{Name: "lb-tiny"}
	id := h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Type = "lb-tiny"
		s.Targets = []string{"198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4"}
	}))
	require.NoError(t, err)

	balancer := h.balancer(t, id)
	assert.Equal(t, []string{"198.51.100.1", "198.51.100.2"}, ipTargets(&balancer))
	assert.Contains(t, balancer.Targets, fakehcloud.ServerTarget(42))
	assert.Equal(t, 2, result.TargetsDropped)
	assert.Zero(t, result.TargetsRefused)
	assert.Equal(t, 2, countCalls(h, http.MethodPost, "/actions/add_target"), "a target past the limit is never sent")
}

func TestServerAndLabelSelectorTargetsFillingTheLimitLeaveNoRoomForIPTargets(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	seed := owned("uid-1", fakehcloud.ServerTarget(41), fakehcloud.ServerTarget(42), fakehcloud.LabelSelectorTarget("role=edge"))
	seed.LoadBalancerType = schema.LoadBalancerType{Name: "lb-tiny"}
	h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb-tiny" }))
	require.NoError(t, err)

	assert.Equal(t, len(nodes), result.TargetsDropped)
	assert.Zero(t, result.TargetsRefused)
	assert.Empty(t, h.fake.Mutations())
}

func TestTypeDowngradeLeavesRoomForServerAndLabelSelectorTargets(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	servers := []schema.LoadBalancerTarget{fakehcloud.ServerTarget(42), fakehcloud.ServerTarget(43)}
	id := h.fake.AddBalancer(owned("uid-1", append(slices.Clone(servers), targetsOf(nodes...)...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb-tiny" }))
	require.NoError(t, err)

	assert.Equal(t, []string{"remove_target", "change_type"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.Equal(t, "lb-tiny", balancer.LoadBalancerType.Name)
	assert.Equal(t, []string{"198.51.100.1"}, ipTargets(&balancer))
	assert.Subset(t, balancer.Targets, servers)
	assert.Equal(t, 1, result.TargetsDropped)
}

func TestTargetsPastTheLimitStayTheSameFromOneReconcileToTheNext(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	require.NoError(t, h.fake.AddType("lb-tiny", 3))
	h.fake.AddBalancer(owned("uid-1"))
	all := []string{"198.51.100.5", "198.51.100.4", "198.51.100.3", "198.51.100.2", "198.51.100.1"}

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb-tiny"; s.Targets = all }))
	require.NoError(t, err)
	h.fake.ResetJournal()

	reordered := slices.Clone(all)
	slices.Reverse(reordered)
	reordered = append(reordered, "198.51.100.3")

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Type = "lb-tiny"; s.Targets = reordered }))
	require.NoError(t, err)

	assert.Empty(t, calls(h.fake.Mutations()))
}

func TestTargetAlreadyDefinedCountsAsPresent(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1")...))
	h.fake.Fail(fault(http.MethodPost, "/actions/add_target", "target_already_defined", http.StatusConflict, 1))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Zero(t, result.TargetsRefused)
}

func TestTargetRejectedWithAPermanentErrorIsLoggedAndSkipped(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fakehcloud.Fault{
		Match: func(r fakehcloud.Request) bool {
			return strings.HasSuffix(r.Path, "/actions/add_target") && strings.Contains(r.Body, `"198.51.100.1"`)
		},
		Status: http.StatusForbidden,
		Code:   "ip_not_owned",
	})

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	balancer := h.balancer(t, id)
	assert.Equal(t, []string{"198.51.100.2"}, ipTargets(&balancer))
	assert.Equal(t, 1, result.TargetsRefused)
	assert.Contains(t, h.logs.String(), "198.51.100.1")
	assert.Contains(t, h.logs.String(), "ip_not_owned")
}

func TestResultCountsTheTargetsHetznerRefused(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fakehcloud.Fault{
		Match: func(r fakehcloud.Request) bool {
			return strings.HasSuffix(r.Path, "/actions/add_target") &&
				(strings.Contains(r.Body, `"198.51.100.1"`) || strings.Contains(r.Body, `"198.51.100.3"`))
		},
		Status: http.StatusForbidden,
		Code:   "ip_not_owned",
	})

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Targets = []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"}
	}))
	require.NoError(t, err)
	assert.Equal(t, 2, result.TargetsRefused)

	result, err = h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Targets = []string{"198.51.100.2"} }))
	require.NoError(t, err)
	assert.Zero(t, result.TargetsRefused)
}

func TestA429OnATargetEndsTheReconcileWithThePauseInsteadOfSkippingIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1")...))
	h.fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodPost, "/actions/add_target"),
		Status: http.StatusTooManyRequests,
		Code:   "rate_limit_exceeded",
		Header: rateLimitHeaders,
	})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	requireClass(t, err, hetzner.ErrRateLimited)
	assert.Equal(t, 1, countCalls(h, http.MethodPost, "/actions/add_target"))
	assert.NotContains(t, h.logs.String(), "target rejected")
}

func TestTemporaryErrorOnATargetEndsTheReconcileAfterTheRetriesInsteadOfSkippingIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1")...))
	h.fake.Fail(fault(http.MethodPost, "/actions/add_target", "locked", http.StatusLocked, 0))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "locked")
	assert.Equal(t, 3, countCalls(h, http.MethodPost, "/actions/add_target"))
	assert.NotContains(t, h.logs.String(), "target rejected")
}

func TestReconcileFailsWhenNoPlannedTargetIsPresent(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1"))
	h.fake.Fail(fault(http.MethodPost, "/actions/add_target", "cloud_resource_ip_not_allowed", http.StatusUnprocessableEntity, 0))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "accepted none of its 2 targets")
	assert.Equal(t, 2, countCalls(h, http.MethodPost, "/actions/add_target"), "every planned target was tried")
}

func TestEmptyTargetSetRemovesEveryIPTargetAndSucceeds(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(owned("uid-1", targetsOf("198.51.100.1", "198.51.100.2")...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Targets = nil }))
	require.NoError(t, err)

	assert.Empty(t, h.balancer(t, id).Targets)
	assert.Zero(t, result.TargetsRefused)
}

func TestMaxTargetsReturnsTheTargetLimitOfTheBalancerType(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	got, err := h.client.MaxTargets(t.Context(), "lb21")
	require.NoError(t, err)

	assert.Equal(t, 75, got)
}

func TestMaxTargetsAsksHetznerOncePerType(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	for range 3 {
		got, err := h.client.MaxTargets(t.Context(), "lb21")
		require.NoError(t, err)
		assert.Equal(t, 75, got)
	}

	assert.Equal(t, []string{"GET /load_balancer_types"}, calls(h.fake.Journal()))
}

func TestMaxTargetsOfAnUnknownTypeIsAnErrorNamingIt(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.MaxTargets(t.Context(), "lb99")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "lb99")
}

// A create request cannot ask for an address in the network, so a public
// balancer gets its network from the network step, with the wanted IP.
func TestNewPublicBalancerIsAttachedToItsNetworkAfterTheCreate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetworkInZones("private", "eu-central")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "10.0.0.5")))
	require.NoError(t, err)

	assert.Nil(t, createRequest(t, h).Network)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.5"}}, h.only(t).PrivateNet)
}

func TestAddedServiceSendsHTTPCheckSettingsOnlyForAnHTTPCheckAndNoEmptyDomain(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Services = nil
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30080), httpChecked(443, 30443, 31000))))
	require.NoError(t, err)

	checks := map[int]*schema.LoadBalancerActionAddServiceRequestHealthCheck{}

	for _, request := range h.fake.Mutations() {
		if strings.HasSuffix(request.Path, "/actions/add_service") {
			var body schema.LoadBalancerActionAddServiceRequest

			require.NoError(t, json.Unmarshal([]byte(request.Body), &body))
			require.NotNil(t, body.ListenPort)
			checks[*body.ListenPort] = body.HealthCheck
		}
	}

	require.Contains(t, checks, 80)
	require.Contains(t, checks, 443)
	assert.Nil(t, checks[80].HTTP, "a TCP check got HTTP settings")
	require.NotNil(t, checks[443].HTTP)
	assert.Nil(t, checks[443].HTTP.Domain, "an HTTP check without a domain sent one")
}

func TestUpdatedServiceWithATCPCheckSendsNoHTTPCheckSettings(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withServices(tcpService(80, 30081))))
	require.NoError(t, err)

	updates := 0

	for _, request := range h.fake.Mutations() {
		if strings.HasSuffix(request.Path, "/actions/update_service") {
			var body schema.LoadBalancerActionUpdateServiceRequest

			require.NoError(t, json.Unmarshal([]byte(request.Body), &body))
			require.NotNil(t, body.HealthCheck)
			assert.Nil(t, body.HealthCheck.HTTP, "a TCP check got HTTP settings")

			updates++
		}
	}

	assert.Equal(t, 1, updates)
}

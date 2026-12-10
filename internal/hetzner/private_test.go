package hetzner_test

import (
	json "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func private(network, ip string) func(*hetzner.Spec) {
	return func(s *hetzner.Spec) {
		s.PublicInterface = false
		s.Network = network
		s.PrivateIP = ip
	}
}

// privateBalancer seeds a balancer of uid-1 without a public interface,
// attached to the given networks at the given addresses.
func privateBalancer(h *harness, attachments ...schema.LoadBalancerPrivateNet) int64 {
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.PublicNet = schema.LoadBalancerPublicNet{IPv4: schema.LoadBalancerPublicNetIPv4{IP: "203.0.113.50"}}
	seed.PrivateNet = attachments

	return h.fake.AddBalancer(seed)
}

func TestPrivateBalancerIsCreatedInItsNetworkWithoutAPublicInterface(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetworkInZones("private", "eu-central")

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", "")))
	require.NoError(t, err)

	var create schema.LoadBalancerCreateRequest

	for _, request := range h.fake.Mutations() {
		if request.Method == http.MethodPost && request.Path == "/load_balancers" {
			require.NoError(t, json.Unmarshal([]byte(request.Body), &create))
		}
	}

	require.NotNil(t, create.PublicInterface)
	assert.False(t, *create.PublicInterface)
	require.NotNil(t, create.Network)
	assert.Equal(t, network, *create.Network)

	balancer := h.only(t)
	assert.False(t, balancer.PublicNet.Enabled)
	require.Len(t, balancer.PrivateNet, 1)
	assert.Equal(t, balancer.PrivateNet[0].IP, result.Balancer.PrivateIP)
	assert.Empty(t, result.Balancer.IPv4, "a public address without a public interface reaches nothing")
	assert.Empty(t, result.Balancer.IPv6)
	assert.NotContains(t, commands(h.fake.Journal()), "attach_to_network")
	assert.NotContains(t, commands(h.fake.Journal()), "disable_public_interface")
}

func TestPrivateBalancerWithoutANetworkIsAnErrorBeforeAnyRequest(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("", "")))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "network")
	assert.Empty(t, h.fake.Journal())
}

func TestPublicInterfaceIsDisabledOnlyOnceTheNetworkIsAttached(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", "10.0.0.5")))
	require.NoError(t, err)

	assert.Equal(t, []string{"attach_to_network", "disable_public_interface"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.False(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.5"}}, balancer.PrivateNet)
}

func TestPublicInterfaceIsEnabledBeforeTheLastNetworkIsDetached(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, []string{"enable_public_interface", "detach_from_network"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.True(t, balancer.PublicNet.Enabled)
	assert.Empty(t, balancer.PrivateNet)
}

func TestPublicInterfaceComesBackWhenWantedWhileTheNetworkStays(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))
	require.NoError(t, err)

	assert.Equal(t, []string{"enable_public_interface"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.True(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}}, balancer.PrivateNet)
}

// The wanted network cannot be attached twice, so moving to another
// address needs the public interface while the balancer is detached.
func TestPrivateBalancerMovingToAnotherAddressKeepsAnInterfaceThroughout(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", "10.0.0.5")))
	require.NoError(t, err)

	assert.Equal(t,
		[]string{"enable_public_interface", "detach_from_network", "attach_to_network", "disable_public_interface"},
		commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.False(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.5"}}, balancer.PrivateNet)
	assert.Equal(t, "10.0.0.5", result.Balancer.PrivateIP)
}

// Turning the public interface on would expose a private balancer, even if
// only for a moment.
func TestDetachingAnExtraNetworkLeavesAPrivateBalancerPrivate(t *testing.T) {
	t.Parallel()

	for _, extraFirst := range []bool{true, false} {
		h := newHarness(t)
		kept := h.fake.AddNetwork("kept")
		gone := h.fake.AddNetwork("gone")
		attachments := []schema.LoadBalancerPrivateNet{{Network: kept, IP: "10.0.0.9"}, {Network: gone, IP: "10.1.0.9"}}

		if extraFirst {
			attachments[0], attachments[1] = attachments[1], attachments[0]
		}

		id := privateBalancer(h, attachments...)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("kept", "")))
		require.NoError(t, err)

		assert.Equal(t, []string{"detach_from_network"}, commands(h.fake.Journal()), "extra network first: %v", extraFirst)

		balancer := h.balancer(t, id)
		assert.False(t, balancer.PublicNet.Enabled)
		assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: kept, IP: "10.0.0.9"}}, balancer.PrivateNet)
	}
}

func TestPrivateBalancerThatAlreadyMatchesGetsNoMutatingCall(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetworkInZones("private", "eu-central")
	spec := newSpec("uid-1", private("private", "10.0.0.77"))

	_, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)
	h.fake.ResetJournal()

	result, err := h.client.Reconcile(t.Context(), spec)
	require.NoError(t, err)

	assert.Empty(t, calls(h.fake.Mutations()))
	assert.Equal(t, "10.0.0.77", result.Balancer.PrivateIP)
}

func TestResultCarriesThePrivateIPHetznerPickedInTheWantedNetwork(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetwork("private")
	id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))
	require.NoError(t, err)

	balancer := h.balancer(t, id)
	require.Len(t, balancer.PrivateNet, 1)
	assert.NotEmpty(t, result.Balancer.PrivateIP)
	assert.Equal(t, balancer.PrivateNet[0].IP, result.Balancer.PrivateIP)
}

// The status can keep the private address even while a later step fails.
func TestFailedReconcileStillReportsThePrivateAddress(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", ""), func(s *hetzner.Spec) {
		s.Type = "lb-unknown"
	}))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "lb-unknown")
	assert.Equal(t, "10.0.0.9", result.Balancer.PrivateIP)
}

func attachTo(network int64, ip string) func(fakehcloud.Request) bool {
	return func(r fakehcloud.Request) bool {
		return strings.HasSuffix(r.Path, "/actions/attach_to_network") &&
			strings.Contains(r.Body, `"network":`+strconv.FormatInt(network, 10)) &&
			strings.Contains(r.Body, ip)
	}
}

func TestPrivateBalancerMovingToAnotherNetworkStaysPrivate(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddNetwork("old")
	wanted := h.fake.AddNetwork("wanted")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: old, IP: "10.1.0.9"})

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("wanted", "10.0.0.5")))
	require.NoError(t, err)

	assert.Equal(t, []string{"attach_to_network", "detach_from_network"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.False(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: wanted, IP: "10.0.0.5"}}, balancer.PrivateNet)
	assert.Equal(t, "10.0.0.5", result.Balancer.PrivateIP)
}

// Hetzner may hold a balancer in one network only.
func TestPrivateBalancerMovingToAnotherNetworkDetachesFirstWhenOnlyOneIsAllowed(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddNetwork("old")
	wanted := h.fake.AddNetwork("wanted")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: old, IP: "10.1.0.9"})
	h.fake.Fail(fakehcloud.Fault{Match: attachTo(wanted, ""), Times: 1, Status: http.StatusConflict, Code: "load_balancer_already_attached"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("wanted", "10.0.0.5")))
	require.NoError(t, err)

	assert.Equal(t,
		[]string{"attach_to_network", "enable_public_interface", "detach_from_network", "attach_to_network", "disable_public_interface"},
		commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.False(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: wanted, IP: "10.0.0.5"}}, balancer.PrivateNet)
}

// A move that cannot finish must not leave a private balancer public with
// no network until someone notices.
func TestFailedMoveLeavesThePrivateBalancerPrivateWhereItWas(t *testing.T) {
	t.Parallel()

	for name, target := range map[string]string{"another address": "private", "another network": "wanted"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			network := h.fake.AddNetwork("private")
			wanted := network

			if target == "wanted" {
				wanted = h.fake.AddNetwork("wanted")
			}

			id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})
			h.fake.Fail(fakehcloud.Fault{Match: attachTo(wanted, "10.0.0.5"), Status: http.StatusConflict, Code: "ip_not_available"})

			result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private(target, "10.0.0.5")))

			require.Error(t, err)
			assert.Contains(t, err.Error(), "ip_not_available")

			if target == "wanted" {
				assert.Equal(t, []string{"attach_to_network"}, commands(h.fake.Journal()),
					"an address Hetzner refuses never moves the balancer out of its network")
			}

			balancer := h.balancer(t, id)
			assert.False(t, balancer.PublicNet.Enabled)
			assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}}, balancer.PrivateNet)
			assert.Empty(t, result.Balancer.IPv4)
		})
	}
}

func TestTemporaryErrorOnTheNewNetworkStopsTheMoveBeforeTheOldNetworkGoes(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	old := h.fake.AddNetwork("old")
	wanted := h.fake.AddNetwork("wanted")
	id := privateBalancer(h, schema.LoadBalancerPrivateNet{Network: old, IP: "10.1.0.9"})
	h.fake.Fail(fakehcloud.Fault{Match: attachTo(wanted, ""), Status: http.StatusServiceUnavailable, Code: "robot_unavailable"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("wanted", "")))

	require.Error(t, err)
	assert.Equal(t, []string{"attach_to_network", "attach_to_network", "attach_to_network"}, commands(h.fake.Journal()),
		"the attach was retried and nothing else changed")

	balancer := h.balancer(t, id)
	assert.False(t, balancer.PublicNet.Enabled)
	assert.Equal(t, []schema.LoadBalancerPrivateNet{{Network: old, IP: "10.1.0.9"}}, balancer.PrivateNet)
}

// A typo in the requested address is refused before anything changes.
func TestPrivateIPOutsideTheNetworkIsAnErrorBeforeAnyChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", "10.9.0.5")))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "10.9.0.5")
	assert.Empty(t, h.fake.Mutations())
}

// Switching the public interface off with no network attached would leave
// the balancer with no interface at all.
func TestPublicInterfaceStaysOnWhileTheWantedNetworkCannotBeAttached(t *testing.T) {
	t.Parallel()

	for name, fault := range map[string]fakehcloud.Fault{
		"permanent": {Status: http.StatusConflict, Code: "ip_not_available"},
		"temporary": {Status: http.StatusServiceUnavailable, Code: "robot_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.fake.AddNetwork("private")
			id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
			fault.Match = fakehcloud.Call(http.MethodPost, "/actions/attach_to_network")
			h.fake.Fail(fault)

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", "10.0.0.5")))

			require.Error(t, err)
			assert.Contains(t, err.Error(), fault.Code)
			assert.NotContains(t, commands(h.fake.Journal()), "disable_public_interface")

			balancer := h.balancer(t, id)
			assert.True(t, balancer.PublicNet.Enabled)
			assert.Empty(t, balancer.PrivateNet)
		})
	}
}

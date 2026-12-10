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

// createRequest returns the body of the one balancer create request.
func createRequest(t *testing.T, h *harness) schema.LoadBalancerCreateRequest {
	t.Helper()

	var found []schema.LoadBalancerCreateRequest

	for _, request := range h.fake.Mutations() {
		if request.Method == http.MethodPost && request.Path == "/load_balancers" {
			var body schema.LoadBalancerCreateRequest

			require.NoError(t, json.Unmarshal([]byte(request.Body), &body))
			found = append(found, body)
		}
	}

	require.Len(t, found, 1, "create requests")

	return found[0]
}

func TestBalancerIsCreatedInTheNetworkZoneWhenNoLocationIsGiven(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone = "", "us-east"
	}))
	require.NoError(t, err)

	create := createRequest(t, h)
	assert.Nil(t, create.Location)
	require.NotNil(t, create.NetworkZone)
	assert.Equal(t, "us-east", *create.NetworkZone)
	assert.Equal(t, "ash", h.only(t).Location.Name)
}

func TestLocationWinsOverTheNetworkZone(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone = "nbg1", "us-east"
	}))
	require.NoError(t, err)

	create := createRequest(t, h)
	assert.Nil(t, create.NetworkZone)
	require.NotNil(t, create.Location)
	assert.Equal(t, "nbg1", *create.Location)
}

func TestPlacementOfAnExistingBalancerIsNeverChanged(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone = "ash", "us-east"
	}))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, "hel1", h.only(t).Location.Name)
}

// primaryIPs seeds a free IPv4 Primary IP named edge-v4 and an IPv6 one
// named edge-v6, both in location, and returns their IDs.
func primaryIPs(h *harness, location string) (int64, int64) {
	v4 := h.fake.AddPrimaryIP(&schema.PrimaryIP{Name: "edge-v4", IP: "198.51.100.40", Location: schema.Location{Name: location}})
	v6 := h.fake.AddPrimaryIP(&schema.PrimaryIP{Name: "edge-v6", Type: "ipv6", IP: "2001:db8:40::1", Location: schema.Location{Name: location}})

	return v4, v6
}

func TestBalancerIsCreatedOnThePrimaryIPsGivenByNameOrID(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	v4, v6 := primaryIPs(h, "hel1")

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.PrimaryIPv4, s.PrimaryIPv6 = "edge-v4", strconv.FormatInt(v6, 10)
	}))
	require.NoError(t, err)

	create := createRequest(t, h)
	require.NotNil(t, create.PublicNet)
	assert.Equal(t, v4, create.PublicNet.IPv4)
	assert.Equal(t, v6, create.PublicNet.IPv6)
	assert.Equal(t, "198.51.100.40", result.Balancer.IPv4)
	assert.Equal(t, "2001:db8:40::1", result.Balancer.IPv6)
	assert.Empty(t, result.PrimaryIPsNotApplied)

	for _, family := range []string{"ipv4", "ipv6"} {
		h := newHarness(t)
		v4, v6 := primaryIPs(h, "hel1")

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
			if family == "ipv4" {
				s.PrimaryIPv4 = "edge-v4"
			} else {
				s.PrimaryIPv6 = "edge-v6"
			}
		}))
		require.NoError(t, err, family)

		create := createRequest(t, h)
		require.NotNil(t, create.PublicNet, "the %s Primary IP alone was not taken", family)

		if family == "ipv4" {
			assert.Equal(t, v4, create.PublicNet.IPv4)
		} else {
			assert.Equal(t, v6, create.PublicNet.IPv6)
		}
	}
}

func TestBalancerInANetworkZoneGoesToTheLocationOfItsPrimaryIP(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	primaryIPs(h, "nbg1")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone, s.PrimaryIPv4 = "", "eu-central", "edge-v4"
	}))
	require.NoError(t, err)

	create := createRequest(t, h)
	require.NotNil(t, create.Location)
	assert.Equal(t, "nbg1", *create.Location)
	assert.Equal(t, "nbg1", h.only(t).Location.Name)
}

func TestPrimaryIPThatCannotBeUsedIsAnErrorNamingItBeforeAnyChange(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		seed *schema.PrimaryIP
		edit func(*hetzner.Spec)
	}{
		"missing":                 {nil, func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge" }},
		"assigned":                {&schema.PrimaryIP{Name: "edge", AssigneeID: new(int64(9)), AssigneeType: "server"}, func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge" }},
		"blocked":                 {&schema.PrimaryIP{Name: "edge", Blocked: true}, func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge" }},
		"of the other family":     {&schema.PrimaryIP{Name: "edge", Type: "ipv6"}, func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge" }},
		"in another location":     {&schema.PrimaryIP{Name: "edge", Location: schema.Location{Name: "fsn1"}}, func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge" }},
		"in another network zone": {&schema.PrimaryIP{Name: "edge", Location: schema.Location{Name: "ash"}}, func(s *hetzner.Spec) { s.Location, s.NetworkZone, s.PrimaryIPv4 = "", "eu-central", "edge" }},
		"in another location than the IPv4 one": {&schema.PrimaryIP{Name: "edge", Type: "ipv6", Location: schema.Location{Name: "fsn1"}}, func(s *hetzner.Spec) {
			s.Location, s.NetworkZone, s.PrimaryIPv4, s.PrimaryIPv6 = "", "eu-central", "edge-v4", "edge"
		}},
		"without a public interface": {&schema.PrimaryIP{Name: "edge"}, func(s *hetzner.Spec) {
			s.PrimaryIPv4, s.PublicInterface, s.Network = "edge", false, "private"
		}},
	} {
		h := newHarness(t)
		// A subnet where the Primary IPs are, so that only the guard each
		// case is about refuses them.
		h.fake.AddNetworkInZones("private", "eu-central")
		h.fake.AddPrimaryIP(&schema.PrimaryIP{Name: "edge-v4", IP: "198.51.100.40", Location: schema.Location{Name: "nbg1"}})

		if tc.seed != nil {
			h.fake.AddPrimaryIP(tc.seed)
		}

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", tc.edit))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), `"edge"`, name)
		assert.Empty(t, h.fake.Mutations(), name)
	}
}

func TestExistingBalancerWithoutTheWantedPrimaryIPsIsReportedAndLeftAlone(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	primaryIPs(h, "hel1")
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.PrimaryIPv4, s.PrimaryIPv6 = "edge-v4", "edge-v6"
	}))
	require.NoError(t, err)
	assert.Equal(t, []string{"edge-v4", "edge-v6"}, result.PrimaryIPsNotApplied)
	assert.Empty(t, h.fake.Mutations())
}

func TestExistingBalancerReportsAWantedPrimaryIPThatDoesNotExist(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.PrimaryIPv4 = "gone" }))
	require.NoError(t, err)
	assert.Equal(t, []string{"gone"}, result.PrimaryIPsNotApplied)
	assert.Empty(t, h.fake.Mutations())
}

func TestExistingBalancerOnTheWantedPrimaryIPsReportsNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	primaryIPs(h, "hel1")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.PrimaryIPv4, s.PrimaryIPv6 = "edge-v4", "edge-v6"
	}))
	require.NoError(t, err)

	h.fake.ResetJournal()

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.PrimaryIPv4, s.PrimaryIPv6 = "edge-v4", "edge-v6"
	}))
	require.NoError(t, err)
	assert.Empty(t, result.PrimaryIPsNotApplied)
	assert.Empty(t, h.fake.Mutations())
}

func TestPrimaryIPsAreNeverChangedOrDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	v4, _ := primaryIPs(h, "hel1")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge-v4" }))
	require.NoError(t, err)
	require.NoError(t, h.release(t, "uid-1"))

	for _, request := range h.fake.Journal() {
		if strings.HasPrefix(request.Path, "/primary_ips") {
			assert.Equal(t, http.MethodGet, request.Method, "%s %s", request.Method, request.Path)
		}
	}

	_, ok := h.fake.PrimaryIP(v4)
	assert.True(t, ok, "the Primary IP went with the balancer")
}

func TestReverseDNSOfThePublicAddressesIsSetOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
	withRDNS := func(s *hetzner.Spec) { s.IPv4RDNS, s.IPv6RDNS = "web.example.com", "web6.example.com" }

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withRDNS))
	require.NoError(t, err)
	assert.Equal(t, []string{"change_dns_ptr", "change_dns_ptr"}, commands(h.fake.Journal()))

	balancer := h.balancer(t, id)
	assert.Equal(t, "web.example.com", balancer.PublicNet.IPv4.DNSPtr)
	assert.Equal(t, "web6.example.com", balancer.PublicNet.IPv6.DNSPtr)

	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-1", withRDNS))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
}

func TestEmptyReverseDNSLeavesItAsItIs(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.PublicNet = schema.LoadBalancerPublicNet{
		Enabled: true,
		IPv4:    schema.LoadBalancerPublicNetIPv4{IP: "203.0.113.9", DNSPtr: "set-by-hand.example.com"},
		IPv6:    schema.LoadBalancerPublicNetIPv6{IP: "2001:db8::9", DNSPtr: "set-by-hand.example.com"},
	}
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
}

func TestReverseDNSIsNotTouchedWithoutAPublicInterface(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetwork("private")
	privateBalancer(h, schema.LoadBalancerPrivateNet{Network: network, IP: "10.0.0.9"})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", private("private", ""), func(s *hetzner.Spec) {
		s.IPv4RDNS = "web.example.com"
	}))
	require.NoError(t, err)
	assert.NotContains(t, commands(h.fake.Journal()), "change_dns_ptr")
}

func TestNetworkOrPrivateIPThatCannotBeUsedMakesNoChangeBeforeTheBalancerExists(t *testing.T) {
	t.Parallel()

	for name, edit := range map[string]func(*hetzner.Spec){
		"missing network":          withNetwork("missing", ""),
		"private IP outside it":    withNetwork("private", "192.0.2.10"),
		"private IP that is not":   withNetwork("private", "ten"),
		"private balancer missing": private("missing", ""),
	} {
		h := newHarness(t)
		h.fake.AddNetwork("private")

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", edit))
		require.Error(t, err, name)
		assert.Empty(t, h.fake.Mutations(), name)
		assert.Empty(t, h.fake.Balancers(), name)
	}
}

func TestResultCarriesTheBalancerWhenALaterStepFails(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.Fail(fault(http.MethodPost, "/actions/add_service", "invalid_input", http.StatusBadRequest, 0))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.Error(t, err)

	balancer := h.only(t)
	assert.Equal(t, balancer.ID, result.Balancer.ID)
	assert.Equal(t, balancer.PublicNet.IPv4.IP, result.Balancer.IPv4)

	for name, step := range map[string]func(*harness) (*hetzner.Spec, fakehcloud.Fault){
		"updating a service": func(*harness) (*hetzner.Spec, fakehcloud.Fault) {
			return newSpec("uid-1", withServices(tcpService(80, 30081))),
				fault(http.MethodPost, "/actions/update_service", "invalid_input", http.StatusBadRequest, 0)
		},
		"deleting a service": func(*harness) (*hetzner.Spec, fakehcloud.Fault) {
			return newSpec("uid-1", withServices(tcpService(8080, 30080))),
				fault(http.MethodPost, "/actions/delete_service", "invalid_input", http.StatusBadRequest, 0)
		},
		"setting the reverse DNS": func(*harness) (*hetzner.Spec, fakehcloud.Fault) {
			return newSpec("uid-1", func(s *hetzner.Spec) { s.IPv4RDNS = "web.example.com" }),
				fault(http.MethodPost, "/actions/change_dns_ptr", "invalid_input", http.StatusBadRequest, 0)
		},
		"deleting a replaced certificate": func(h *harness) (*hetzner.Spec, fakehcloud.Fault) {
			old := h.fake.AddCertificate(managed("uid-1", "web.shop-old", "completed", "old.example.com"))
			h.fake.AddCertificate(managed("uid-1", "web.shop-new", "completed", "web.example.com"))

			return newSpec("uid-1", withManagedCertificate("web.example.com")),
				fault(http.MethodDelete, "/certificates/"+strconv.FormatInt(old, 10), "invalid_input", http.StatusBadRequest, 0)
		},
	} {
		h := newHarness(t)
		id := h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
		spec, failure := step(h)
		h.fake.Fail(failure)

		result, err := h.client.Reconcile(t.Context(), spec)
		require.Error(t, err, name)
		assert.Equal(t, id, result.Balancer.ID, name)
	}
}

func TestBalancerWithoutLocationOrNetworkZoneGoesToTheLocationOfItsPrimaryIP(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	primaryIPs(h, "nbg1")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone, s.PrimaryIPv4 = "", "", "edge-v4"
	}))
	require.NoError(t, err)

	create := createRequest(t, h)
	require.NotNil(t, create.Location)
	assert.Equal(t, "nbg1", *create.Location)
}

func TestLookupThatFailsMakesNoChange(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		path string
		edit func(*hetzner.Spec)
	}{
		"Primary IP":           {"/primary_ips", func(s *hetzner.Spec) { s.PrimaryIPv4 = "edge-v4" }},
		"certificate by name":  {"/certificates", withServices(tcpService(80, 30080), httpsService("web-cert"))},
		"managed certificates": {"/certificates", withManagedCertificate("web.example.com")},
	} {
		h := newHarness(t)
		primaryIPs(h, "hel1")
		h.fake.AddCertificate(&schema.Certificate{Name: "web-cert"})
		h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
		h.fake.Fail(fault(http.MethodGet, tc.path, "forbidden", http.StatusForbidden, 0))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", tc.edit))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "forbidden", name)
		assert.Empty(t, h.fake.Mutations(), name)
	}
}

// placedBy returns where the one create request places its balancer: the
// location it names, or else the network zone it names.
func placedBy(t *testing.T, h *harness) (string, string) {
	t.Helper()

	var location, zone string

	create := createRequest(t, h)
	if create.Location != nil {
		location = *create.Location
	}

	if create.NetworkZone != nil {
		zone = *create.NetworkZone
	}

	return location, zone
}

func TestBalancerWithoutLocationZoneOrPrimaryIPGoesToTheZoneOfItsNetwork(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetworkInZones("private", "us-east")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone, s.Network = "", "", "private"
	}))
	require.NoError(t, err)

	location, zone := placedBy(t, h)
	assert.Empty(t, location)
	assert.Equal(t, "us-east", zone)
}

func TestBalancerWithNothingToPlaceItByGoesToHel1(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone = "", ""
	}))
	require.NoError(t, err)

	location, zone := placedBy(t, h)
	assert.Equal(t, "hel1", location)
	assert.Empty(t, zone)
}

func TestNetworkWithoutOneZoneLeavesTheBalancerToHel1(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetworkInZones("private", "eu-central", "us-east")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone, s.Network = "", "", "private"
	}))
	require.NoError(t, err)

	location, zone := placedBy(t, h)
	assert.Equal(t, "hel1", location)
	assert.Empty(t, zone)
}

func TestEarlierPlacementWinsOverTheZoneOfTheNetwork(t *testing.T) {
	t.Parallel()

	for name, test := range map[string]struct {
		// zones are the network's; a single zone would place the balancer
		// itself, and the zone of the spec must be one of them.
		zones          []string
		edit           func(*hetzner.Spec)
		location, zone string
	}{
		"location of the spec": {
			zones:    []string{"eu-central"},
			edit:     func(s *hetzner.Spec) { s.Location = "fsn1" },
			location: "fsn1",
		},
		"network zone of the spec": {
			zones: []string{"eu-central", "us-east"},
			edit:  func(s *hetzner.Spec) { s.Location, s.NetworkZone = "", "us-east" },
			zone:  "us-east",
		},
		"location of the Primary IP": {
			zones:    []string{"eu-central"},
			edit:     func(s *hetzner.Spec) { s.Location, s.PrimaryIPv4 = "", "edge-v4" },
			location: "nbg1",
		},
	} {
		h := newHarness(t)
		h.fake.AddNetworkInZones("private", test.zones...)
		primaryIPs(h, "nbg1")

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Network = "private" }, test.edit))
		require.NoError(t, err, name)

		location, zone := placedBy(t, h)
		assert.Equal(t, test.location, location, name)
		assert.Equal(t, test.zone, zone, name)
	}
}

func TestPlacementFallbackNeverMovesAnExistingBalancer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Location = schema.Location{Name: "ash"}
	h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone = "", ""
	}))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, "ash", h.only(t).Location.Name)
}

func TestPrimaryIPOutsideTheZoneOfTheNetworkIsAnErrorBeforeAnyChange(t *testing.T) {
	t.Parallel()

	for name, placement := range map[string]func(*hetzner.Spec){
		"without a location or zone":       func(s *hetzner.Spec) { s.Location = "" },
		"in the Primary IP's location":     func(s *hetzner.Spec) { s.Location = "nbg1" },
		"in the Primary IP's network zone": func(s *hetzner.Spec) { s.Location, s.NetworkZone = "", "eu-central" },
	} {
		h := newHarness(t)
		h.fake.AddNetworkInZones("private", "us-east")
		primaryIPs(h, "nbg1")

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", placement, func(s *hetzner.Spec) {
			s.Network, s.PrimaryIPv4 = "private", "edge-v4"
		}))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), `"edge-v4"`, name)
		assert.Contains(t, err.Error(), `"private"`, name)
		assert.Empty(t, h.fake.Mutations(), name)
	}
}

// The API spec does not say what Hetzner does with a create that names
// neither a location nor a network zone, so none is ever sent.
func TestCreateRequestAlwaysNamesALocationOrANetworkZone(t *testing.T) {
	t.Parallel()

	for name, edit := range map[string]func(*hetzner.Spec){
		"nothing to place it by":            func(s *hetzner.Spec) { s.Location = "" },
		"network in several zones":          func(s *hetzner.Spec) { s.Location, s.Network = "", "spread" },
		"network in one zone":               func(s *hetzner.Spec) { s.Location, s.Network = "", "single" },
		"Primary IP":                        func(s *hetzner.Spec) { s.Location, s.PrimaryIPv4 = "", "edge-v4" },
		"network zone":                      func(s *hetzner.Spec) { s.Location, s.NetworkZone = "", "eu-central" },
		"location":                          func(s *hetzner.Spec) { s.Location = "fsn1" },
		"private, in a network in one zone": func(s *hetzner.Spec) { s.Location, s.Network, s.PublicInterface = "", "single", false },
	} {
		h := newHarness(t)
		h.fake.AddNetworkInZones("spread", "eu-central", "us-east")
		h.fake.AddNetworkInZones("single", "eu-central")
		primaryIPs(h, "nbg1")

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", edit))
		require.NoError(t, err, name)

		location, zone := placedBy(t, h)
		assert.True(t, location != "" || zone != "", "%s: the create named neither a location nor a network zone", name)
	}
}

func TestPrimaryIPInTheLocationOfTheSpecIsTakenWhateverTheNetworkZoneOfTheSpec(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	primaryIPs(h, "nbg1")

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Location, s.NetworkZone, s.PrimaryIPv4 = "nbg1", "us-east", "edge-v4"
	}))
	require.NoError(t, err)

	location, zone := placedBy(t, h)
	assert.Equal(t, "nbg1", location)
	assert.Empty(t, zone)
}

// A balancer in a zone where its network has no subnet cannot join it, and
// a public one would be left without its network.
func TestCreateWhosePlacementIsOutsideTheZonesOfItsNetworkIsRefusedBeforeAnyChange(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		zones []string
		edit  func(*hetzner.Spec)
		says  []string
	}{
		"location of the spec": {
			[]string{"us-east"},
			func(s *hetzner.Spec) { s.Location = "nbg1" },
			[]string{`"private"`, "us-east", "robotlb/lb-location"},
		},
		"network zone of the spec": {
			[]string{"us-east"},
			func(s *hetzner.Spec) { s.Location, s.NetworkZone = "", "eu-central" },
			[]string{`"private"`, "us-east", "robotlb/lb-location"},
		},
		"hel1 fallback": {
			[]string{"us-east", "us-west"},
			func(s *hetzner.Spec) { s.Location = "" },
			[]string{`"private"`, "us-east", "us-west", "robotlb/lb-location"},
		},
		"network without a subnet": {
			nil, func(s *hetzner.Spec) { s.Location = "hel1" },
			[]string{`"private"`, "add a subnet", "robotlb/lb-location"},
		},
		"private, location of the spec": {
			[]string{"us-east"},
			func(s *hetzner.Spec) { s.Location, s.PublicInterface = "nbg1", false },
			[]string{`"private"`, "us-east", "robotlb/lb-location"},
		},
		"network with several subnets in a zone": {
			[]string{"us-west", "us-east", "us-east"},
			func(s *hetzner.Spec) { s.Location = "nbg1" },
			[]string{`"private"`, "are in us-east, us-west, so", "robotlb/lb-location"},
		},
		"location that does not exist": {
			[]string{"eu-central"},
			func(s *hetzner.Spec) { s.Location = "nowhere1" },
			[]string{`"nowhere1"`, "does not exist"},
		},
	} {
		h := newHarness(t)
		h.fake.AddNetworkInZones("private", tc.zones...)

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Network = "private" }, tc.edit))
		require.Error(t, err, name)

		for _, part := range tc.says {
			assert.Contains(t, err.Error(), part, name)
		}

		assert.Empty(t, h.fake.Mutations(), name)
	}
}

func TestExistingBalancerOutsideTheZonesOfItsNetworkIsNeitherMovedNorRefused(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	network := h.fake.AddNetworkInZones("private", "us-east")
	// Seeded already in the network, so that no attach, which the API
	// would refuse in this zone, takes part.
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.PrivateNet = []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}}
	id := h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))
	require.NoError(t, err)
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, "hel1", h.balancer(t, id).Location.Name)
}

func TestLocationIsLookedUpOnlyToCreateABalancerInANetwork(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		existing bool
		network  string
	}{
		"new balancer without a network":   {false, ""},
		"existing balancer with a network": {true, "private"},
	} {
		h := newHarness(t)
		h.fake.AddNetworkInZones("private", "eu-central")

		if tc.existing {
			h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
		}

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork(tc.network, "")))
		require.NoError(t, err, name)

		for _, request := range h.fake.Journal() {
			assert.False(t, strings.HasPrefix(request.Path, "/locations"), "%s: %s %s", name, request.Method, request.Path)
		}
	}
}

func TestLocationLookupThatFailsMakesNoChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddNetworkInZones("private", "eu-central")
	h.fake.Fail(fault(http.MethodGet, "/locations", "forbidden", http.StatusForbidden, 0))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", withNetwork("private", "")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden")
	assert.Empty(t, h.fake.Mutations())
}

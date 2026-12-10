package fakehcloud_test

import (
	"net/http"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func createOpts(name string, edit ...func(*hcloud.LoadBalancerCreateOpts)) hcloud.LoadBalancerCreateOpts {
	opts := hcloud.LoadBalancerCreateOpts{Name: name, LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"}}
	for _, change := range edit {
		change(&opts)
	}

	return opts
}

func requireAPIError(t *testing.T, err error, code hcloud.ErrorCode) {
	t.Helper()

	require.Error(t, err)
	assert.True(t, hcloud.IsError(err, code), "want %s, got %v", code, err)
}

func TestFakePlacesABalancerInTheLocationOrInTheFirstLocationOfTheNetworkZone(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	api := client(t, fake)

	inZone, _, err := api.LoadBalancer.Create(t.Context(), createOpts("zone", func(o *hcloud.LoadBalancerCreateOpts) {
		o.NetworkZone = "eu-central"
	}))
	require.NoError(t, err)
	assert.Equal(t, "fsn1", inZone.LoadBalancer.Location.Name)
	assert.Equal(t, hcloud.NetworkZone("eu-central"), inZone.LoadBalancer.Location.NetworkZone)

	inLocation, _, err := api.LoadBalancer.Create(t.Context(), createOpts("location", func(o *hcloud.LoadBalancerCreateOpts) {
		o.Location = &hcloud.Location{Name: "ash"}
	}))
	require.NoError(t, err)
	assert.Equal(t, "ash", inLocation.LoadBalancer.Location.Name)
	assert.Equal(t, hcloud.NetworkZone("us-east"), inLocation.LoadBalancer.Location.NetworkZone)

	seeded, ok := fake.Balancer(fake.AddBalancer(&schema.LoadBalancer{Name: "seeded"}))
	require.True(t, ok)
	assert.Equal(t, "eu-central", seeded.Location.NetworkZone)
}

func TestFakeRefusesAnUnknownLocationOrNetworkZone(t *testing.T) {
	t.Parallel()

	api := client(t, fakehcloud.New())

	_, _, err := api.LoadBalancer.Create(t.Context(), createOpts("a", func(o *hcloud.LoadBalancerCreateOpts) {
		o.Location = &hcloud.Location{Name: "atlantis"}
	}))
	requireAPIError(t, err, hcloud.ErrorCodeInvalidInput)

	_, _, err = api.LoadBalancer.Create(t.Context(), createOpts("b", func(o *hcloud.LoadBalancerCreateOpts) {
		o.NetworkZone = "moon"
	}))
	requireAPIError(t, err, hcloud.ErrorCodeInvalidInput)
}

func TestFakeListsAndGetsPrimaryIPs(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "edge-v4"})
	fake.AddPrimaryIP(&schema.PrimaryIP{Name: "edge-v6", Type: "ipv6", Location: schema.Location{Name: "fsn1"}})
	api := client(t, fake)

	byName, _, err := api.PrimaryIP.GetByName(t.Context(), "edge-v4")
	require.NoError(t, err)
	require.NotNil(t, byName)
	assert.Equal(t, id, byName.ID)
	assert.Equal(t, hcloud.PrimaryIPTypeIPv4, byName.Type)
	assert.Equal(t, "hel1", byName.Location.Name)
	assert.Equal(t, hcloud.NetworkZone("eu-central"), byName.Location.NetworkZone)
	assert.NotNil(t, byName.IP)

	byID, _, err := api.PrimaryIP.GetByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, byID)
	assert.Equal(t, "edge-v4", byID.Name)

	v6, _, err := api.PrimaryIP.GetByName(t.Context(), "edge-v6")
	require.NoError(t, err)
	require.NotNil(t, v6)
	assert.Equal(t, hcloud.PrimaryIPTypeIPv6, v6.Type)
	assert.Equal(t, "fsn1", v6.Location.Name)

	missing, _, err := api.PrimaryIP.GetByName(t.Context(), "nothing")
	require.NoError(t, err)
	assert.Nil(t, missing)
}

func TestFakeCreatesABalancerOnPrimaryIPsAndAssignsThem(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	v4 := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "v4", IP: "198.51.100.40"})
	v6 := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "v6", Type: "ipv6", IP: "2001:db8:40::1"})
	api := client(t, fake)

	created, _, err := api.LoadBalancer.Create(t.Context(), createOpts("web", func(o *hcloud.LoadBalancerCreateOpts) {
		o.Location = &hcloud.Location{Name: "hel1"}
		o.PublicNet = &hcloud.LoadBalancerCreateOptsPublicNet{IPv4: &hcloud.PrimaryIP{ID: v4}, IPv6: &hcloud.PrimaryIP{ID: v6}}
	}))
	require.NoError(t, err)

	balancer := created.LoadBalancer
	assert.Equal(t, v4, balancer.PublicNet.IPv4.ID)
	assert.Equal(t, "198.51.100.40", balancer.PublicNet.IPv4.IP.String())
	assert.Equal(t, v6, balancer.PublicNet.IPv6.ID)
	assert.Equal(t, "2001:db8:40::1", balancer.PublicNet.IPv6.IP.String())

	for _, id := range []int64{v4, v6} {
		ip, ok := fake.PrimaryIP(id)
		require.True(t, ok)
		require.NotNil(t, ip.AssigneeID)
		assert.Equal(t, balancer.ID, *ip.AssigneeID)
		assert.Equal(t, "load_balancer", ip.AssigneeType)
	}
}

func TestFakeRefusesPrimaryIPsTheAPIWouldRefuse(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	assigned := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "assigned", AssigneeID: new(int64(9)), AssigneeType: "server"})
	blocked := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "blocked", Blocked: true})
	v6 := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "v6", Type: "ipv6"})
	elsewhere := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "elsewhere", Location: schema.Location{Name: "ash"}})
	free := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "free"})
	api := client(t, fake)

	for name, tc := range map[string]struct {
		edit func(*hcloud.LoadBalancerCreateOpts)
		code hcloud.ErrorCode
	}{
		"assigned":        {publicNet(assigned, 0), "primary_ip_assigned"},
		"blocked":         {publicNet(blocked, 0), "primary_ip_blocked"},
		"other family":    {publicNet(v6, 0), "primary_ip_version_mismatch"},
		"other location":  {publicNet(elsewhere, 0), "primary_ip_location_mismatch"},
		"missing":         {publicNet(999, 0), hcloud.ErrorCodeNotFound},
		"no public iface": {func(o *hcloud.LoadBalancerCreateOpts) { publicNet(free, 0)(o); o.PublicInterface = new(false) }, hcloud.ErrorCodeInvalidInput},
		"zone of the other": {func(o *hcloud.LoadBalancerCreateOpts) {
			publicNet(elsewhere, 0)(o)
			o.Location = nil
			o.NetworkZone = "eu-central"
		}, "primary_ip_location_mismatch"},
	} {
		_, _, err := api.LoadBalancer.Create(t.Context(), createOpts("web-"+name, tc.edit))
		require.Error(t, err, name)
		assert.True(t, hcloud.IsError(err, tc.code), "%s: want %s, got %v", name, tc.code, err)
	}

	assert.Empty(t, fake.Balancers())

	ip, ok := fake.PrimaryIP(free)
	require.True(t, ok)
	assert.Nil(t, ip.AssigneeID, "a refused create assigned the Primary IP")
}

// publicNet asks for the Primary IPs with the given IDs, 0 for none, in
// hel1.
func publicNet(v4, v6 int64) func(*hcloud.LoadBalancerCreateOpts) {
	return func(o *hcloud.LoadBalancerCreateOpts) {
		o.Location = &hcloud.Location{Name: "hel1"}
		o.PublicNet = &hcloud.LoadBalancerCreateOptsPublicNet{}

		if v4 != 0 {
			o.PublicNet.IPv4 = &hcloud.PrimaryIP{ID: v4}
		}

		if v6 != 0 {
			o.PublicNet.IPv6 = &hcloud.PrimaryIP{ID: v6}
		}
	}
}

func TestFakeDeletesAPrimaryIPWithItsBalancerOnlyWhenItsAutoDeleteIsOn(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	kept := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "kept"})
	dropped := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "dropped", Type: "ipv6", AutoDelete: true})
	api := client(t, fake)

	created, _, err := api.LoadBalancer.Create(t.Context(), createOpts("web", publicNet(kept, dropped)))
	require.NoError(t, err)

	_, _, err = api.LoadBalancer.DeleteWithResult(t.Context(), created.LoadBalancer)
	require.NoError(t, err)

	ip, ok := fake.PrimaryIP(kept)
	require.True(t, ok, "a Primary IP without auto_delete went with its balancer")
	assert.Nil(t, ip.AssigneeID)
	assert.Equal(t, "unassigned", ip.AssigneeType)

	_, ok = fake.PrimaryIP(dropped)
	assert.False(t, ok, "a Primary IP with auto_delete outlived its balancer")
}

func TestFakeChangesTheReverseDNSOfTheBalancersPublicAddressesOnly(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddBalancer(&schema.LoadBalancer{Name: "web"})
	api := client(t, fake)

	balancer, _, err := api.LoadBalancer.GetByID(t.Context(), id)
	require.NoError(t, err)

	for _, ip := range []string{balancer.PublicNet.IPv4.IP.String(), balancer.PublicNet.IPv6.IP.String()} {
		action, _, err := api.LoadBalancer.ChangeDNSPtr(t.Context(), balancer, ip, new("web.example.com"))
		require.NoError(t, err)
		require.NoError(t, api.Action.WaitFor(t.Context(), action))
	}

	got, ok := fake.Balancer(id)
	require.True(t, ok)
	assert.Equal(t, "web.example.com", got.PublicNet.IPv4.DNSPtr)
	assert.Equal(t, "web.example.com", got.PublicNet.IPv6.DNSPtr)

	_, _, err = api.LoadBalancer.ChangeDNSPtr(t.Context(), balancer, "192.0.2.99", new("other.example.com"))
	requireAPIError(t, err, hcloud.ErrorCodeInvalidInput)
}

func TestFakeImplementsNoChangeToAPrimaryIP(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddPrimaryIP(&schema.PrimaryIP{Name: "v4"})
	api := client(t, fake)

	_, err := api.PrimaryIP.Delete(t.Context(), &hcloud.PrimaryIP{ID: id})
	require.Error(t, err)

	_, _, err = api.PrimaryIP.Unassign(t.Context(), id)
	require.Error(t, err)

	_, ok := fake.PrimaryIP(id)
	assert.True(t, ok)
	assert.Len(t, fake.Journal(), 2)
	assert.Equal(t, http.MethodDelete, fake.Journal()[0].Method)
}

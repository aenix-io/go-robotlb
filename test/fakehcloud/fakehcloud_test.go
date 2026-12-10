package fakehcloud_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func client(t *testing.T, fake *fakehcloud.Server) *hcloud.Client {
	t.Helper()

	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	return hcloud.NewClient(
		hcloud.WithEndpoint(server.URL),
		hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: hcloud.ConstantBackoff(0)}),
	)
}

func TestFakeListsBalancersByLabelSelectorAndExactName(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.AddBalancer(&schema.LoadBalancer{Name: "web", Labels: map[string]string{"owner": "a"}})
	fake.AddBalancer(&schema.LoadBalancer{Name: "web.shop", Labels: map[string]string{"owner": "b"}})
	api := client(t, fake)

	byLabel, err := api.LoadBalancer.AllWithOpts(t.Context(), hcloud.LoadBalancerListOpts{ListOpts: hcloud.ListOpts{LabelSelector: "owner=b"}})
	require.NoError(t, err)
	require.Len(t, byLabel, 1)
	assert.Equal(t, "web.shop", byLabel[0].Name)

	byName, err := api.LoadBalancer.AllWithOpts(t.Context(), hcloud.LoadBalancerListOpts{Name: "web"})
	require.NoError(t, err)
	require.Len(t, byName, 1)
	assert.Equal(t, "web", byName[0].Name)

	all, err := api.LoadBalancer.AllWithOpts(t.Context(), hcloud.LoadBalancerListOpts{Name: ""})
	require.NoError(t, err)
	assert.Len(t, all, 2, "an empty name filter lists everything, as the API does")
}

func TestFakeAnswersAFaultTheGivenNumberOfTimesAndJournalsEveryRequest(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodGet, "/load_balancer_types"),
		Times:  2,
		Status: http.StatusLocked,
		Code:   "locked",
		Header: http.Header{"Ratelimit-Limit": {"3600"}},
	})
	api := client(t, fake)

	for range 2 {
		_, resp, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
		require.True(t, hcloud.IsError(err, hcloud.ErrorCodeLocked), "%v", err)
		assert.Equal(t, 3600, resp.Meta.Ratelimit.Limit)
	}

	lbType, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err)
	assert.Equal(t, 25, lbType.MaxTargets)

	journal := fake.Journal()
	require.Len(t, journal, 3)
	assert.Equal(t, "lb11", journal[2].Query.Get("name"))
	assert.Empty(t, fake.Mutations())
}

func TestFakeKeepsActionsRunningForTheGivenNumberOfPolls(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddBalancer(&schema.LoadBalancer{Name: "web"})
	fake.KeepActionsRunning(2)
	api := client(t, fake)

	action, _, err := api.LoadBalancer.ChangeAlgorithm(t.Context(), &hcloud.LoadBalancer{ID: id},
		hcloud.LoadBalancerChangeAlgorithmOpts{Type: hcloud.LoadBalancerAlgorithmTypeLeastConnections})
	require.NoError(t, err)
	require.Equal(t, hcloud.ActionStatusRunning, action.Status)

	require.NoError(t, api.Action.WaitFor(t.Context(), action))

	polls := 0
	for _, request := range fake.Journal() {
		if request.Path == "/actions" {
			polls++
		}
	}

	assert.Equal(t, 2, polls)

	balancer, ok := fake.Balancer(id)
	require.True(t, ok)
	assert.Equal(t, "least_connections", balancer.Algorithm.Type)
}

func TestClockSleepMovesTimeForwardAndRecordsTheDuration(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)
	clock := fakehcloud.NewClock(start)

	require.NoError(t, clock.Sleep(t.Context(), time.Second))
	clock.Advance(time.Minute)

	assert.Equal(t, start.Add(time.Minute+time.Second), clock.Now())
	assert.Equal(t, []time.Duration{time.Second}, clock.Sleeps())
}

func TestFakeCreatesABalancerInANetworkWithoutAPublicInterface(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	network := fake.AddNetwork("private")
	api := client(t, fake)

	created, _, err := api.LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name:             "web",
		LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"},
		Location:         &hcloud.Location{Name: "hel1"},
		PublicInterface:  new(false),
		Network:          &hcloud.Network{ID: network},
	})
	require.NoError(t, err)

	balancer, ok := fake.Balancer(created.LoadBalancer.ID)
	require.True(t, ok)
	assert.False(t, balancer.PublicNet.Enabled)
	require.Len(t, balancer.PrivateNet, 1)
	assert.Equal(t, network, balancer.PrivateNet[0].Network)
}

func TestFakeNeverLeavesABalancerWithoutAnInterface(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	network := fake.AddNetwork("private")
	public := fake.AddBalancer(&schema.LoadBalancer{Name: "public"})
	private := fake.AddBalancer(&schema.LoadBalancer{
		Name:       "private",
		PublicNet:  schema.LoadBalancerPublicNet{IPv4: schema.LoadBalancerPublicNetIPv4{IP: "203.0.113.9"}},
		PrivateNet: []schema.LoadBalancerPrivateNet{{Network: network, IP: "10.0.0.9"}},
	})
	api := client(t, fake)

	_, _, err := api.LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name:             "nowhere",
		LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"},
		PublicInterface:  new(false),
	})
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeInvalidInput), "created with no interface: %v", err)

	_, _, err = api.LoadBalancer.DisablePublicInterface(t.Context(), &hcloud.LoadBalancer{ID: public})
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeInvalidInput), "public interface off without a network: %v", err)

	_, _, err = api.LoadBalancer.DetachFromNetwork(t.Context(), &hcloud.LoadBalancer{ID: private},
		hcloud.LoadBalancerDetachFromNetworkOpts{Network: &hcloud.Network{ID: network}})
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeInvalidInput), "last network detached from a private balancer: %v", err)

	_, _, err = api.LoadBalancer.EnablePublicInterface(t.Context(), &hcloud.LoadBalancer{ID: private})
	require.NoError(t, err)

	balancer, ok := fake.Balancer(private)
	require.True(t, ok)
	assert.True(t, balancer.PublicNet.Enabled)
}

func TestFakeNeverGivesACreatedBalancerTheIDOfASeededOne(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	for id := range int64(10) {
		fake.AddBalancer(&schema.LoadBalancer{ID: id + 1, Name: fmt.Sprintf("seeded-%d", id+1)})
	}

	created, _, err := client(t, fake).LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name:             "web",
		LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"},
		Location:         &hcloud.Location{Name: "hel1"},
	})
	require.NoError(t, err)
	assert.Greater(t, created.LoadBalancer.ID, int64(10))
	assert.Len(t, fake.Balancers(), 11, "no seeded balancer was replaced")
}

func TestFakeRefusesABalancerTypeTwiceOrWithoutANameOrRoomForTargets(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	require.Error(t, fake.AddType("lb11", 3))
	require.Error(t, fake.AddType("", 3))
	require.Error(t, fake.AddType("lb-none", 0))

	all, err := client(t, fake).LoadBalancerType.All(t.Context())
	require.NoError(t, err)

	limits := map[string]int{}
	for _, lbType := range all {
		limits[lbType.Name] = lbType.MaxTargets
	}

	assert.Equal(t, map[string]int{"lb11": 25, "lb21": 75, "lb31": 150}, limits)
}

func TestFakeRefusesToSeedABalancerOverAnother(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddBalancer(&schema.LoadBalancer{Name: "first"})

	assert.Panics(t, func() { fake.AddBalancer(&schema.LoadBalancer{ID: id, Name: "second"}) })

	balancer, ok := fake.Balancer(id)
	require.True(t, ok)
	assert.Equal(t, "first", balancer.Name)
}

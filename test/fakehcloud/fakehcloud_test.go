package fakehcloud_test

import (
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

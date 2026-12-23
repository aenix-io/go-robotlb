package fakehcloud_test

import (
	json "encoding/json/v2"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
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
		hcloud.WithHTTPClient(server.Client()),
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

	limits := map[string][2]int{}
	for _, lbType := range all {
		limits[lbType.Name] = [2]int{lbType.MaxTargets, lbType.MaxServices}
	}

	assert.Equal(t, map[string][2]int{"lb11": {25, 5}, "lb21": {75, 15}, "lb31": {150, 30}}, limits)
}

func TestFakeRefusesATypeThatHoldsFewerServicesThanTheBalancerHas(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	seed := &schema.LoadBalancer{Name: "web", LoadBalancerType: schema.LoadBalancerType{Name: "lb21"}}

	for port := range 6 {
		seed.Services = append(seed.Services, schema.LoadBalancerService{Protocol: "tcp", ListenPort: 81 + port, DestinationPort: 30081 + port})
	}

	id := fake.AddBalancer(seed)

	_, _, err := client(t, fake).LoadBalancer.ChangeType(t.Context(), &hcloud.LoadBalancer{ID: id},
		hcloud.LoadBalancerChangeTypeOpts{LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"}})
	require.Error(t, err)
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeInvalidLoadBalancerType), "%v", err)

	balancer, ok := fake.Balancer(id)
	require.True(t, ok)
	assert.Equal(t, "lb21", balancer.LoadBalancerType.Name)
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

func TestFakeKeepsAFaultApartFromLaterChangesToItsHeader(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	header := http.Header{"Ratelimit-Limit": {"3600"}}
	fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodGet, "/load_balancer_types"),
		Times:  1,
		Status: http.StatusLocked,
		Header: header,
	})
	header.Set("Ratelimit-Limit", "1")

	_, resp, err := client(t, fake).LoadBalancerType.GetByName(t.Context(), "lb11")
	require.Error(t, err)
	assert.Equal(t, 3600, resp.Meta.Ratelimit.Limit)
}

func TestFakeRefusesAFaultWithNegativeTimesOrAStatusThatIsNotAnError(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()

	for _, fault := range []fakehcloud.Fault{
		{Times: -1, Status: http.StatusLocked},
		{},
		{Status: http.StatusOK},
		{Status: 399},
		{Status: 600},
	} {
		assert.PanicsWithError(t,
			fmt.Sprintf("a fault needs a status from 400 to 599 and times of 0 or more, not status %d and times %d", fault.Status, fault.Times),
			func() { fake.Fail(fault) }, "%+v", fault)
	}

	_, _, err := client(t, fake).LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err, "no refused fault was added")
}

// A panic in a caller's matcher fails its request without leaving the
// fake locked.
func TestFakeStaysUsableAfterAFaultMatcherPanics(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.Fail(fakehcloud.Fault{Match: func(fakehcloud.Request) bool { panic("matcher") }, Status: http.StatusLocked})

	_, _, err := client(t, fake).LoadBalancerType.GetByName(t.Context(), "lb11")
	require.Error(t, err)

	done := make(chan struct{})

	go func() {
		fake.Journal()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fake stayed locked after the matcher panicked")
	}
}

func TestFakeRefusesANetworkWithoutAName(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()

	assert.PanicsWithError(t, "a network needs a name", func() { fake.AddNetwork("") })

	networks, err := client(t, fake).Network.All(t.Context())
	require.NoError(t, err)
	assert.Empty(t, networks)
}

func TestFakeListsBalancersByIDWhateverTheirDistance(t *testing.T) {
	t.Parallel()

	// The largest ID a seed may have, and one far enough below zero that
	// the difference of the two does not fit in an int64.
	last, first := int64(math.MaxInt64-1<<32), int64(-1<<33)

	fake := fakehcloud.New()
	fake.AddBalancer(&schema.LoadBalancer{ID: last, Name: "last"})
	fake.AddBalancer(&schema.LoadBalancer{ID: first, Name: "first"})

	// Balancers are kept in a map, so each call may start from either
	// order; a hundred calls miss a wrong comparator about once in half a
	// million runs.
	for range 100 {
		balancers := fake.Balancers()
		require.Len(t, balancers, 2)
		require.Equal(t, []int64{first, last}, []int64{balancers[0].ID, balancers[1].ID})
	}
}

// The API reports a health check on every service; a seed without one
// gets the default check a created service has.
func TestFakeGivesASeededServiceWithoutAHealthCheckTheDefaultOne(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	id := fake.AddBalancer(&schema.LoadBalancer{
		Name: "web",
		Services: []schema.LoadBalancerService{
			{Protocol: "tcp", ListenPort: 80, DestinationPort: 30080},
			{
				Protocol: "tcp", ListenPort: 443, DestinationPort: 30443,
				HealthCheck: &schema.LoadBalancerServiceHealthCheck{Protocol: "tcp", Port: 30443, Interval: 5, Timeout: 3, Retries: 2},
			},
		},
	})

	_, _, err := client(t, fake).LoadBalancer.UpdateService(t.Context(), &hcloud.LoadBalancer{ID: id}, 80,
		hcloud.LoadBalancerUpdateServiceOpts{HealthCheck: &hcloud.LoadBalancerUpdateServiceOptsHealthCheck{Retries: new(5)}})
	require.NoError(t, err)

	balancer, ok := fake.Balancer(id)
	require.True(t, ok)
	require.Len(t, balancer.Services, 2)
	require.NotNil(t, balancer.Services[0].HealthCheck)
	assert.Equal(t, "tcp", balancer.Services[0].HealthCheck.Protocol)
	assert.Equal(t, 30080, balancer.Services[0].HealthCheck.Port)
	assert.Equal(t, 5, balancer.Services[0].HealthCheck.Retries)
	assert.Equal(t, &schema.LoadBalancerServiceHealthCheck{Protocol: "tcp", Port: 30443, Interval: 5, Timeout: 3, Retries: 2},
		balancer.Services[1].HealthCheck, "a seeded check is kept")
}

// The fake hands out IDs above the largest it has seen, so a seed leaves
// room for 2^32 more of them; one above that is refused.
func TestFakeRefusesToSeedAnIDThatLeavesNoRoomForTheIDsAfterIt(t *testing.T) {
	t.Parallel()

	const largest = int64(math.MaxInt64 - 1<<32)

	fake := fakehcloud.New()
	fake.AddBalancer(&schema.LoadBalancer{ID: largest, Name: "last"})

	created, _, err := client(t, fake).LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name:             "web",
		LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"},
		Location:         &hcloud.Location{Name: "hel1"},
	})
	require.NoError(t, err)
	assert.Equal(t, largest+1, created.LoadBalancer.ID)

	// largest+1 is taken by now, so the refused seeds use an ID no one has.
	for name, seed := range map[string]func(){
		"balancer":    func() { fake.AddBalancer(&schema.LoadBalancer{ID: largest + 2, Name: "over"}) },
		"certificate": func() { fake.AddCertificate(&schema.Certificate{ID: largest + 2, Name: "over"}) },
		"primary IP":  func() { fake.AddPrimaryIP(&schema.PrimaryIP{ID: largest + 2, Name: "over"}) },
	} {
		assert.Panics(t, seed, name)
	}
}

// typesPage is a page of the balancer types the fake answers.
type typesPage struct {
	schema.LoadBalancerTypeListResponse

	Meta schema.Meta `json:"meta"`
}

// listTypes asks server for the page of balancer types query names.
func listTypes(t *testing.T, server *httptest.Server, query string) typesPage {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/load_balancer_types?"+query, nil)
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)

	defer func() { require.NoError(t, resp.Body.Close()) }()

	var page typesPage

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.UnmarshalRead(resp.Body, &page))
	require.NotNil(t, page.Meta.Pagination)

	return page
}

func TestFakeAnswersAPageFarPastTheLastOneWithAnEmptyList(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(fakehcloud.New())
	t.Cleanup(server.Close)

	assert.Empty(t, listTypes(t, server, "page=4611686018427387904&per_page=4").LoadBalancerTypes)
}

func TestFakeNamesTheLastPageOfAListThatFillsItExactly(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(fakehcloud.New())
	t.Cleanup(server.Close)

	total := listTypes(t, server, "").Meta.Pagination.TotalEntries
	require.Positive(t, total)

	page := listTypes(t, server, "per_page="+strconv.Itoa(total))
	assert.Len(t, page.LoadBalancerTypes, total)
	assert.Equal(t, 1, page.Meta.Pagination.LastPage)
	assert.Zero(t, page.Meta.Pagination.NextPage)
}

func TestFakeSeedsANetworkWithACloudSubnetInEachZone(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.AddNetworkInZones("private", "eu-central", "us-east")

	network, _, err := client(t, fake).Network.GetByName(t.Context(), "private")
	require.NoError(t, err)
	require.NotNil(t, network)

	zones := make([]hcloud.NetworkZone, 0, len(network.Subnets))
	for _, subnet := range network.Subnets {
		assert.Equal(t, hcloud.NetworkSubnetTypeCloud, subnet.Type)
		zones = append(zones, subnet.NetworkZone)
	}

	assert.Equal(t, []hcloud.NetworkZone{"eu-central", "us-east"}, zones)
}

func TestFakeAnswersALocationByNameWithItsNetworkZone(t *testing.T) {
	t.Parallel()

	api := client(t, fakehcloud.New())

	location, _, err := api.Location.GetByName(t.Context(), "nbg1")
	require.NoError(t, err)
	require.NotNil(t, location)
	assert.Equal(t, hcloud.NetworkZone("eu-central"), location.NetworkZone)

	missing, _, err := api.Location.GetByName(t.Context(), "nowhere1")
	require.NoError(t, err)
	assert.Nil(t, missing)

	all, err := api.Location.All(t.Context())
	require.NoError(t, err)
	assert.Len(t, all, 6, "a list without a name holds every location")
}

// A balancer of the default location can join a network seeded by name.
func TestFakeSeedsANetworkByNameWithACloudSubnetInTheZoneOfItsDefaultLocation(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.AddNetwork("private")

	network, _, err := client(t, fake).Network.GetByName(t.Context(), "private")
	require.NoError(t, err)
	require.NotNil(t, network)
	require.Len(t, network.Subnets, 1)
	assert.Equal(t, hcloud.NetworkSubnetTypeCloud, network.Subnets[0].Type)
	assert.Equal(t, hcloud.NetworkZone("eu-central"), network.Subnets[0].NetworkZone)
}

// correlationID returns the X-Correlation-ID of the error answer server
// gives to a GET of path.
func correlationID(t *testing.T, server *httptest.Server, path string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.GreaterOrEqual(t, resp.StatusCode, http.StatusBadRequest, path)

	return resp.Header.Get("X-Correlation-ID")
}

func TestFakeGivesEveryJSONErrorACorrelationIDOfItsOwnUnlessAFaultScriptsOne(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.Fail(fakehcloud.Fault{Match: fakehcloud.Call(http.MethodGet, "/networks"), Times: 1, Status: http.StatusForbidden, Code: "forbidden"})
	fake.Fail(fakehcloud.Fault{
		Match: fakehcloud.Call(http.MethodGet, "/primary_ips"), Times: 1, Status: http.StatusForbidden, Code: "forbidden",
		Header: http.Header{"X-Correlation-Id": {"scripted"}},
	})
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	ids := map[string]bool{}

	for _, path := range []string{"/networks", "/load_balancers/999", "/load_balancers/999"} {
		id := correlationID(t, server, path)
		require.NotEmpty(t, id, path)

		ids[id] = true
	}

	assert.Len(t, ids, 3, "two answers shared a correlation ID")
	assert.Equal(t, "scripted", correlationID(t, server, "/primary_ips"))
}

// As the API does, a balancer joins a network only in a zone where the
// network has a subnet, when it is created in the network or attached.
func TestFakeRefusesABalancerInAZoneWhereTheNetworkHasNoSubnet(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	network := fake.AddNetworkInZones("private", "us-east")
	api := client(t, fake)

	_, _, err := api.LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name: "private", LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"},
		Location: &hcloud.Location{Name: "hel1"}, Network: &hcloud.Network{ID: network}, PublicInterface: new(false),
	})
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeNoSubnetAvailable), "create: %v", err)

	public, _, err := api.LoadBalancer.Create(t.Context(), hcloud.LoadBalancerCreateOpts{
		Name: "public", LoadBalancerType: &hcloud.LoadBalancerType{Name: "lb11"}, Location: &hcloud.Location{Name: "hel1"},
	})
	require.NoError(t, err)

	_, _, err = api.LoadBalancer.AttachToNetwork(t.Context(), public.LoadBalancer, hcloud.LoadBalancerAttachToNetworkOpts{
		Network: &hcloud.Network{ID: network},
	})
	assert.True(t, hcloud.IsError(err, hcloud.ErrorCodeNoSubnetAvailable), "attach: %v", err)
}

func TestFakeAnswersAnUnknownPathOrMethodWithTheAPIsJSONError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(fakehcloud.New())
	t.Cleanup(server.Close)

	for _, tc := range []struct {
		method, path, code string
		status             int
	}{
		{http.MethodGet, "/nothing_here", "not_found", http.StatusNotFound},
		{http.MethodDelete, "/load_balancer_types", "method_not_allowed", http.StatusMethodNotAllowed},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, server.URL+tc.path, nil)
		require.NoError(t, err)

		resp, err := server.Client().Do(req)
		require.NoError(t, err)

		var body schema.ErrorResponse

		decodeErr := json.UnmarshalRead(resp.Body, &body)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, tc.status, resp.StatusCode, tc.path)
		require.NoError(t, decodeErr, "%s %s answered without the API's JSON error", tc.method, tc.path)
		assert.Equal(t, tc.code, body.Error.Code, tc.path)

		if tc.status == http.StatusMethodNotAllowed {
			assert.Contains(t, resp.Header.Get("Allow"), http.MethodGet, "a 405 names the methods the path takes")
		}
	}
}

// A fault's header keys are canonicalized, so a key written in another
// case still replaces the header the fake would set itself.
func TestFakeCanonicalizesTheHeaderKeysOfAFault(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	fake.Fail(fakehcloud.Fault{
		Match: fakehcloud.Call(http.MethodGet, "/networks"), Times: 1, Status: http.StatusForbidden, Code: "forbidden",
		Header: http.Header{"x-correlation-id": {"scripted"}},
	})
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/networks", nil)
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, []string{"scripted"}, resp.Header.Values("X-Correlation-ID"))
}

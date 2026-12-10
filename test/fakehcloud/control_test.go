package fakehcloud_test

import (
	"bytes"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// controlled serves a new fake with its control endpoints and returns the
// server URL and an hcloud client for its API.
func controlled(t *testing.T) (string, *hcloud.Client) {
	t.Helper()

	server := httptest.NewServer(fakehcloud.New().Handler())
	t.Cleanup(server.Close)

	return server.URL, hcloud.NewClient(
		hcloud.WithEndpoint(server.URL),
		hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: hcloud.ConstantBackoff(0)}),
	)
}

// call sends body as JSON to the control endpoint and decodes the answer
// into out when out is not nil. It returns the status.
func call(t *testing.T, method, url string, body, out any) int {
	t.Helper()

	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)

		payload = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(t.Context(), method, url, payload)
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)

	defer func() { require.NoError(t, resp.Body.Close()) }()

	if out != nil {
		require.NoError(t, json.UnmarshalRead(resp.Body, out))
	}

	return resp.StatusCode
}

func TestControlSeedsABalancerTheAPIThenReturns(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}

	status := call(t, http.MethodPost, url+"/_fake/balancers",
		map[string]any{"name": "web", "labels": map[string]string{"robotlb/service-uid": "uid-1"}}, &seeded)
	require.Equal(t, http.StatusCreated, status)

	balancer, _, err := api.LoadBalancer.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, balancer)
	assert.Equal(t, "web", balancer.Name)
	assert.Equal(t, "uid-1", balancer.Labels["robotlb/service-uid"])

	var listed []map[string]any
	require.Equal(t, http.StatusOK, call(t, http.MethodGet, url+"/_fake/balancers", nil, &listed))
	require.Len(t, listed, 1)
	assert.Equal(t, "web", listed[0]["name"])
}

func TestControlSeedsNetworksAndBalancerTypes(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, http.MethodPost, url+"/_fake/networks", map[string]any{"name": "private"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, http.MethodPost, url+"/_fake/types", map[string]any{"name": "lb-tiny", "maxTargets": 3}, nil))

	network, _, err := api.Network.GetByName(t.Context(), "private")
	require.NoError(t, err)
	require.NotNil(t, network)
	assert.Equal(t, seeded.ID, network.ID)

	lbType, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb-tiny")
	require.NoError(t, err)
	require.NotNil(t, lbType)
	assert.Equal(t, 3, lbType.MaxTargets)
}

func TestControlScriptsAFaultForTheRequestsItMatches(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	require.Equal(t, http.StatusNoContent, call(t, http.MethodPost, url+"/_fake/faults", map[string]any{
		"method":     http.MethodGet,
		"pathSuffix": "/load_balancer_types",
		"times":      1,
		"status":     http.StatusLocked,
		"code":       "locked",
		"header":     map[string][]string{"Ratelimit-Limit": {"3600"}},
	}, nil))

	_, resp, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.True(t, hcloud.IsError(err, hcloud.ErrorCodeLocked), "%v", err)
	assert.Equal(t, 3600, resp.Meta.Ratelimit.Limit)

	_, _, err = api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err, "the fault answered only once")

	_, _, err = api.Network.GetByName(t.Context(), "private")
	require.NoError(t, err, "a request the fault does not match is handled")
}

func TestControlScriptsAFaultByBodyAndWithARawAnswer(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, http.MethodPost, url+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, http.MethodPost, url+"/_fake/faults", map[string]any{
		"method":       http.MethodPost,
		"pathSuffix":   "/actions/add_target",
		"bodyContains": "198.51.100.1",
		"status":       http.StatusBadGateway,
		"body":         "<html>502 Bad Gateway</html>",
	}, nil))

	balancer := &hcloud.LoadBalancer{ID: seeded.ID}

	_, _, err := api.LoadBalancer.AddIPTarget(t.Context(), balancer, hcloud.LoadBalancerAddIPTargetOpts{IP: []byte{198, 51, 100, 1}})
	require.ErrorIs(t, err, hcloud.ErrStatusCode, "an answer without the API's JSON error")

	_, _, err = api.LoadBalancer.AddIPTarget(t.Context(), balancer, hcloud.LoadBalancerAddIPTargetOpts{IP: []byte{198, 51, 100, 2}})
	require.NoError(t, err)
}

func TestControlJournalListsTheAPIRequestsAndCanBeCleared(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	_, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err)

	var journal []fakehcloud.Request
	require.Equal(t, http.StatusOK, call(t, http.MethodGet, url+"/_fake/journal", nil, &journal))
	require.Len(t, journal, 1, "control requests stay out of the journal")
	assert.Equal(t, http.MethodGet, journal[0].Method)
	assert.Equal(t, "/load_balancer_types", journal[0].Path)
	assert.Equal(t, "lb11", journal[0].Query.Get("name"))
	assert.Contains(t, journal[0].UserAgent, "hcloud-go")

	require.Equal(t, http.StatusNoContent, call(t, http.MethodDelete, url+"/_fake/journal", nil, nil))
	require.Equal(t, http.StatusOK, call(t, http.MethodGet, url+"/_fake/journal", nil, &journal))
	assert.Empty(t, journal)
}

func TestControlKeepsActionsRunningForTheGivenNumberOfPolls(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, http.MethodPost, url+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, http.MethodPost, url+"/_fake/actions", map[string]any{"runningPolls": 1}, nil))

	action, _, err := api.LoadBalancer.ChangeAlgorithm(t.Context(), &hcloud.LoadBalancer{ID: seeded.ID},
		hcloud.LoadBalancerChangeAlgorithmOpts{Type: hcloud.LoadBalancerAlgorithmTypeLeastConnections})
	require.NoError(t, err)
	assert.Equal(t, hcloud.ActionStatusRunning, action.Status)
}

func TestControlAnswersHealthAndRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()

	url, _ := controlled(t)

	assert.Equal(t, http.StatusOK, call(t, http.MethodGet, url+"/_fake/health", nil, nil))
	assert.Equal(t, http.StatusNotFound, call(t, http.MethodGet, url+"/_fake/nothing", nil, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, call(t, http.MethodPut, url+"/_fake/journal", nil, nil))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/_fake/balancers", bytes.NewReader([]byte("{")))
	require.NoError(t, err)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

// A fault answers with an error status; anything else would break the
// answer to every request it matches.
func TestControlTakesAFaultOnlyWithAnErrorStatus(t *testing.T) {
	t.Parallel()

	url, api := controlled(t)

	for _, spec := range []map[string]any{
		{"pathSuffix": "/load_balancer_types"},
		{"pathSuffix": "/load_balancer_types", "status": http.StatusOK},
		{"pathSuffix": "/load_balancer_types", "status": 399},
		{"pathSuffix": "/load_balancer_types", "status": 600},
		{"pathSuffix": "/load_balancer_types", "status": http.StatusLocked, "times": -1},
	} {
		var refused struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}

		assert.Equal(t, http.StatusBadRequest, call(t, http.MethodPost, url+"/_fake/faults", spec, &refused), "%v", spec)
		assert.Equal(t, "invalid_input", refused.Error.Code, "refused for its values, not as JSON that does not parse: %v", spec)
	}

	for _, status := range []int{http.StatusBadRequest, 599} {
		spec := map[string]any{"pathSuffix": "/networks", "status": status, "times": 1}
		assert.Equal(t, http.StatusNoContent, call(t, http.MethodPost, url+"/_fake/faults", spec, nil), "%v", spec)
	}

	_, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err, "no refused fault was added")
}

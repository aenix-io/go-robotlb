package fakehcloud_test

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// controlled serves a new fake with its control endpoints and returns the
// server and an hcloud client for its API.
func controlled(t *testing.T) (*httptest.Server, *hcloud.Client) {
	t.Helper()

	server := httptest.NewServer(fakehcloud.New().Handler())
	t.Cleanup(server.Close)

	return server, hcloud.NewClient(
		hcloud.WithEndpoint(server.URL),
		hcloud.WithHTTPClient(server.Client()),
		hcloud.WithRetryOpts(hcloud.RetryOpts{MaxRetries: 0}),
		hcloud.WithPollOpts(hcloud.PollOpts{BackoffFunc: hcloud.ConstantBackoff(0)}),
	)
}

// call sends body as JSON to the control endpoint and decodes the answer
// into out when out is not nil. It returns the status.
func call(t *testing.T, server *httptest.Server, method, url string, body, out any) int {
	t.Helper()

	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		require.NoError(t, err)

		payload = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(t.Context(), method, url, payload)
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)

	defer func() { require.NoError(t, resp.Body.Close()) }()

	if out != nil {
		require.NoError(t, json.UnmarshalRead(resp.Body, out))
	}

	return resp.StatusCode
}

// raw sends body as it is and returns the status and the answer.
func raw(t *testing.T, server *httptest.Server, method, url, body string) (int, []byte) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)

	defer func() { require.NoError(t, resp.Body.Close()) }()

	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, answer
}

func TestControlSeedsABalancerTheAPIThenReturns(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}

	status := call(t, server, http.MethodPost, server.URL+"/_fake/balancers",
		map[string]any{"name": "web", "labels": map[string]string{"robotlb/service-uid": "uid-1"}}, &seeded)
	require.Equal(t, http.StatusCreated, status)

	balancer, _, err := api.LoadBalancer.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, balancer)
	assert.Equal(t, "web", balancer.Name)
	assert.Equal(t, "uid-1", balancer.Labels["robotlb/service-uid"])

	var listed []map[string]any
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/balancers", nil, &listed))
	require.Len(t, listed, 1)
	assert.Equal(t, "web", listed[0]["name"])
}

func TestControlSeedsNetworksAndBalancerTypes(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/networks", map[string]any{"name": "private"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, server.URL+"/_fake/types", map[string]any{"name": "lb-tiny", "maxTargets": 3}, nil))

	network, _, err := api.Network.GetByName(t.Context(), "private")
	require.NoError(t, err)
	require.NotNil(t, network)
	assert.Equal(t, seeded.ID, network.ID)
	require.Len(t, network.Subnets, 1, "a network seeded by name has a subnet a balancer can join")
	assert.Equal(t, hcloud.NetworkZone("eu-central"), network.Subnets[0].NetworkZone)

	lbType, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb-tiny")
	require.NoError(t, err)
	require.NotNil(t, lbType)
	assert.Equal(t, 3, lbType.MaxTargets)
}

func TestControlScriptsAFaultForTheRequestsItMatches(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, server.URL+"/_fake/faults", map[string]any{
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

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, server.URL+"/_fake/faults", map[string]any{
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

	server, api := controlled(t)

	_, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err)

	var journal []fakehcloud.Request
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/journal", nil, &journal))
	require.Len(t, journal, 1, "control requests stay out of the journal")
	assert.Equal(t, http.MethodGet, journal[0].Method)
	assert.Equal(t, "/load_balancer_types", journal[0].Path)
	assert.Equal(t, "lb11", journal[0].Query.Get("name"))
	assert.Contains(t, journal[0].UserAgent, "hcloud-go")

	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodDelete, server.URL+"/_fake/journal", nil, nil))
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/journal", nil, &journal))
	assert.Empty(t, journal)
}

func TestControlKeepsActionsRunningForTheGivenNumberOfPolls(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))
	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, server.URL+"/_fake/actions", map[string]any{"runningPolls": 1}, nil))

	action, _, err := api.LoadBalancer.ChangeAlgorithm(t.Context(), &hcloud.LoadBalancer{ID: seeded.ID},
		hcloud.LoadBalancerChangeAlgorithmOpts{Type: hcloud.LoadBalancerAlgorithmTypeLeastConnections})
	require.NoError(t, err)
	assert.Equal(t, hcloud.ActionStatusRunning, action.Status)
}

func TestControlAnswersHealthAndRefusesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()

	server, _ := controlled(t)

	assert.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/health", nil, nil))
	assert.Equal(t, http.StatusNotFound, call(t, server, http.MethodGet, server.URL+"/_fake/nothing", nil, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, call(t, server, http.MethodPut, server.URL+"/_fake/journal", nil, nil))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/_fake/balancers", bytes.NewReader([]byte("{")))
	require.NoError(t, err)

	resp, err := server.Client().Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
}

// A fault answers with an error status; anything else would break the
// answer to every request it matches.
func TestControlTakesAFaultOnlyWithAnErrorStatus(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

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

		assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/faults", spec, &refused), "%v", spec)
		assert.Equal(t, "invalid_input", refused.Error.Code, "refused for its values, not as JSON that does not parse: %v", spec)
	}

	for _, status := range []int{http.StatusBadRequest, 599} {
		spec := map[string]any{"pathSuffix": "/networks", "status": status, "times": 1}
		assert.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, server.URL+"/_fake/faults", spec, nil), "%v", spec)
	}

	_, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err, "no refused fault was added")
}

func TestControlRefusesKeysItDoesNotKnow(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	for path, body := range map[string]map[string]any{
		"/_fake/faults":    {"PathSuffix": "/load_balancer_types", "status": http.StatusLocked},
		"/_fake/balancers": {"name": "web", "lables": map[string]string{"owner": "a"}},
		"/_fake/networks":  {"name": "private", "range": "10.0.0.0/8"},
		"/_fake/types":     {"name": "lb-tiny", "maxTargets": 3, "max_targets": 3},
		"/_fake/actions":   {"polls": 1},
	} {
		var refused struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}

		assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+path, body, &refused), "%s %v", path, body)
		assert.Equal(t, "json_error", refused.Error.Code, "refused for the key, not for a value: %s %v", path, body)
	}

	_, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb11")
	require.NoError(t, err, "no fault was added")

	var listed []map[string]any
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/balancers", nil, &listed))
	assert.Empty(t, listed)

	network, _, err := api.Network.GetByName(t.Context(), "private")
	require.NoError(t, err)
	assert.Nil(t, network)

	lbType, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb-tiny")
	require.NoError(t, err)
	assert.Nil(t, lbType)
}

func TestControlRefusesABalancerTypeThatExists(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var refused struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}

	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/types", map[string]any{"name": "lb11", "maxTargets": 3}, &refused))
	assert.Equal(t, "invalid_input", refused.Error.Code)

	all, err := api.LoadBalancerType.All(t.Context())
	require.NoError(t, err)

	var named []*hcloud.LoadBalancerType

	for _, lbType := range all {
		if lbType.Name == "lb11" {
			named = append(named, lbType)
		}
	}

	require.Len(t, named, 1)
	assert.Equal(t, 25, named[0].MaxTargets)
}

func TestJournalAndAPIErrorsStayWholeJSONAfterARequestThatIsNotUTF8(t *testing.T) {
	t.Parallel()

	server, _ := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))

	status, answer := raw(t, server, http.MethodPost, fmt.Sprintf("%s/load_balancers/%d/actions/%%FF", server.URL, seeded.ID), "")
	assert.Equal(t, http.StatusNotFound, status)
	assert.True(t, jsontext.Value(answer).IsValid(), "%q", answer)

	status, _ = raw(t, server, http.MethodPost, server.URL+"/load_balancers", "\xff")
	assert.Equal(t, http.StatusBadRequest, status)

	var journal []fakehcloud.Request
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/journal", nil, &journal))
	require.Len(t, journal, 2)
	assert.Equal(t, fmt.Sprintf("/load_balancers/%d/actions/\uFFFD", seeded.ID), journal[0].Path)
	assert.Equal(t, "\uFFFD", journal[1].Body)
}

func TestControlWritesEmptyListsAndMapsAsTheAPIDoes(t *testing.T) {
	t.Parallel()

	server, _ := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/balancers", map[string]any{"name": "web"}, &seeded))
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/networks", map[string]any{"name": "private"}, nil))

	_, balancer := raw(t, server, http.MethodGet, fmt.Sprintf("%s/load_balancers/%d", server.URL, seeded.ID), "")
	for _, field := range []string{`"targets":[]`, `"services":[]`, `"private_net":[]`} {
		assert.Contains(t, string(balancer), field)
	}

	_, networks := raw(t, server, http.MethodGet, server.URL+"/networks?name=private", "")
	for _, field := range []string{`"labels":{}`, `"routes":[]`, `"servers":[]`} {
		assert.Contains(t, string(networks), field)
	}
}

func TestFaultSpecKeepsTheFaultItReturned(t *testing.T) {
	t.Parallel()

	spec := fakehcloud.FaultSpec{
		PathSuffix: "/networks",
		Status:     http.StatusLocked,
		Header:     http.Header{"Ratelimit-Limit": {"3600"}},
	}
	fault := spec.Fault()

	spec.PathSuffix = "/load_balancers"
	spec.Header.Set("Ratelimit-Limit", "1")

	assert.True(t, fault.Match(fakehcloud.Request{Path: "/networks"}))
	assert.False(t, fault.Match(fakehcloud.Request{Path: "/load_balancers"}))
	assert.Equal(t, "3600", fault.Header.Get("Ratelimit-Limit"))
}

func TestControlRefusesASeedThatReplacesABalancerOrNamesNoType(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/balancers", map[string]any{"name": "first"}, &seeded))

	for _, refused := range []struct {
		path string
		body map[string]any
	}{
		{"/_fake/balancers", map[string]any{"id": seeded.ID, "name": "second"}},
		{"/_fake/types", map[string]any{"name": "", "maxTargets": 3}},
		{"/_fake/types", map[string]any{"name": "lb-none", "maxTargets": 0}},
	} {
		var answer struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}

		assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+refused.path, refused.body, &answer), "%v", refused)
		assert.Equal(t, "invalid_input", answer.Error.Code, "%v", refused)
	}

	balancer, _, err := api.LoadBalancer.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	assert.Equal(t, "first", balancer.Name)

	lbType, _, err := api.LoadBalancerType.GetByName(t.Context(), "lb-none")
	require.NoError(t, err)
	assert.Nil(t, lbType)
}

func TestControlRefusesANetworkWithoutAName(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var refused struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}

	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/networks", map[string]any{"name": ""}, &refused))
	assert.Equal(t, "invalid_input", refused.Error.Code)

	networks, err := api.Network.All(t.Context())
	require.NoError(t, err)
	assert.Empty(t, networks)
}

func TestControlSeedsAPrimaryIPWithItsLocationAssigneeAutoDeleteAndBlock(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/primary_ips", map[string]any{
		"name": "edge-v4", "type": "ipv4", "location": map[string]any{"name": "fsn1"},
		"assignee_id": 42, "assignee_type": "load_balancer", "auto_delete": true, "blocked": true,
	}, &seeded))

	primary, _, err := api.PrimaryIP.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, primary)
	assert.Equal(t, "edge-v4", primary.Name)
	assert.Equal(t, "fsn1", primary.Location.Name)
	assert.Equal(t, int64(42), primary.AssigneeID)
	assert.True(t, primary.AutoDelete)
	assert.True(t, primary.Blocked)

	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/primary_ips", map[string]any{"id": seeded.ID}, nil),
		"a seed under a taken ID")
}

func TestControlSeedsAnUploadedCertificateAndListsTheCertificates(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/certificates", map[string]any{
		"name": "web-cert", "type": "uploaded", "domain_names": []string{"web.example.com"},
	}, &seeded))

	certificate, _, err := api.Certificate.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, certificate)
	assert.Equal(t, "web-cert", certificate.Name)
	assert.Equal(t, hcloud.CertificateTypeUploaded, certificate.Type)

	var listed []map[string]any
	require.Equal(t, http.StatusOK, call(t, server, http.MethodGet, server.URL+"/_fake/certificates", nil, &listed))
	require.Len(t, listed, 1)
	assert.Equal(t, "web-cert", listed[0]["name"])
	assert.Contains(t, listed[0], "used_by")

	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/certificates", map[string]any{"id": seeded.ID}, nil),
		"a seed under a taken ID")
}

func TestControlSetsTheIssuanceOfAManagedCertificateWithItsReason(t *testing.T) {
	t.Parallel()

	server, api := controlled(t)

	var seeded struct {
		ID int64 `json:"id"`
	}
	require.Equal(t, http.StatusCreated, call(t, server, http.MethodPost, server.URL+"/_fake/certificates", map[string]any{
		"name": "web.shop-cert", "type": "managed", "domain_names": []string{"web.example.com"},
		"status": map[string]any{"issuance": "pending"},
	}, &seeded))

	issuance := fmt.Sprintf("%s/_fake/certificates/%d/issuance", server.URL, seeded.ID)

	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, issuance, map[string]any{"status": "failed", "reason": "no DNS record"}, nil))

	certificate, _, err := api.Certificate.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	require.NotNil(t, certificate.Status)
	assert.Equal(t, hcloud.CertificateStatusTypeFailed, certificate.Status.Issuance)
	require.NotNil(t, certificate.Status.Error)
	assert.Equal(t, "no DNS record", certificate.Status.Error.Message)

	require.Equal(t, http.StatusNoContent, call(t, server, http.MethodPost, issuance, map[string]any{"status": "completed", "reason": "stale"}, nil))

	certificate, _, err = api.Certificate.GetByID(t.Context(), seeded.ID)
	require.NoError(t, err)
	assert.Equal(t, hcloud.CertificateStatusTypeCompleted, certificate.Status.Issuance)
	assert.Nil(t, certificate.Status.Error, "an issued certificate carries no error, whatever the reason")

	for name, body := range map[string]map[string]any{
		"unknown status": {"status": "almost"},
		"unknown key":    {"status": "pending", "why": "typo"},
	} {
		assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, issuance, body, nil), name)
	}

	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/certificates/999/issuance",
		map[string]any{"status": "completed"}, nil), "a certificate that does not exist")
	var refused schema.ErrorResponse
	assert.Equal(t, http.StatusBadRequest, call(t, server, http.MethodPost, server.URL+"/_fake/certificates/web/issuance",
		map[string]any{"status": "completed"}, &refused), "an ID that is not a number")
	assert.Contains(t, refused.Error.Message, `"web"`, "the refusal names the ID it could not read")
}

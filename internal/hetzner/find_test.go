package hetzner_test

import (
	json "encoding/json/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/hetznercloud/hcloud-go/v2/hcloud/schema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// mutationsOn returns the mutating requests on the balancer with id.
func mutationsOn(h *harness, id int64) []string {
	out := []string{}

	for _, request := range h.fake.Mutations() {
		if request.Path == balancerPath(id) || strings.HasPrefix(request.Path, balancerPath(id)+"/") {
			out = append(out, request.Method+" "+request.Path)
		}
	}

	return out
}

func unlabelled(name string, targets ...schema.LoadBalancerTarget) *schema.LoadBalancer {
	return &schema.LoadBalancer{Name: name, Targets: targets}
}

func TestServiceWithoutABalancerGetsOneCreatedWithItsNameLabelTypeLocationAndAlgorithm(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	var creates []fakehcloud.Request

	for _, request := range h.fake.Mutations() {
		if request.Method == http.MethodPost && request.Path == "/load_balancers" {
			creates = append(creates, request)
		}
	}

	require.Len(t, creates, 1)

	var body schema.LoadBalancerCreateRequest
	require.NoError(t, json.Unmarshal([]byte(creates[0].Body), &body))

	assert.Equal(t, "web.shop", body.Name)
	assert.Equal(t, "lb11", body.LoadBalancerType.Name)
	require.NotNil(t, body.Location)
	assert.Equal(t, "hel1", *body.Location)
	require.NotNil(t, body.Algorithm)
	assert.Equal(t, "least_connections", body.Algorithm.Type)
	require.NotNil(t, body.Labels)
	assert.Equal(t, map[string]string{hetzner.OwnerLabel: "uid-1"}, *body.Labels)
	require.NotNil(t, body.PublicInterface)
	assert.True(t, *body.PublicInterface)
	assert.Empty(t, body.Services, "services are added after creation")
	assert.Empty(t, body.Targets, "targets are added after creation")
	assert.Nil(t, body.Network, "the network is attached after creation")

	assert.Equal(t, map[string]string{hetzner.OwnerLabel: "uid-1"}, h.only(t).Labels)
}

func TestBalancerLabelledWithTheServiceUIDIsUsedWhateverItsName(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf("198.51.100.1", "198.51.100.2")...)
	seed.Name = "named-by-hand"
	id := h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, id, result.Balancer.ID)
	assert.Empty(t, h.fake.Mutations())

	for _, request := range h.fake.Journal() {
		if request.Path == "/load_balancers" {
			assert.False(t, request.Query.Has("name"), "no lookup by name once the label found it")
		}
	}
}

func TestResultCarriesTheBalancerIDNameAndAddresses(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, hetzner.Balancer{
		ID:   balancer.ID,
		Name: "web.shop",
		IPv4: balancer.PublicNet.IPv4.IP,
		IPv6: balancer.PublicNet.IPv6.IP,
	}, result.Balancer)
	assert.NotEmpty(t, result.Balancer.IPv4)
	assert.Zero(t, result.TargetsRefused)
}

// The status can show the address even while a later step fails.
func TestFailedReconcileStillReturnsTheBalancerItFound(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := roundRobin(h)
	h.fake.Fail(fault(http.MethodPost, "/actions/change_algorithm", "invalid_input", http.StatusBadRequest, 0))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Equal(t, id, result.Balancer.ID)
	assert.NotEmpty(t, result.Balancer.IPv4)
}

func TestSeveralBalancersLabelledWithTheServiceUIDAreAnErrorAndGetNoChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	first := owned("uid-1")
	first.Name = "first"
	second := owned("uid-1")
	second.Name = "second"
	h.fake.AddBalancer(first)
	h.fake.AddBalancer(second)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "uid-1")
	assert.Empty(t, h.fake.Mutations())
}

func TestUnlabelledBalancerUnderTheNameIsAdoptedKeepingItsNameAndLabels(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := unlabelled("web.shop", targetsOf("198.51.100.1", "192.0.2.10")...)
	seed.Labels = map[string]string{"team": "payments"}
	id := h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, id, result.Balancer.ID)
	assert.Equal(t, "web.shop", balancer.Name)
	assert.Equal(t, map[string]string{"team": "payments", hetzner.OwnerLabel: "uid-1"}, balancer.Labels)
}

func TestUnlabelledBalancerUnderTheLegacyNameIsAdoptedKeepingItsName(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(unlabelled("web", targetsOf("198.51.100.2")...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	balancer := h.only(t)
	assert.Equal(t, "web", balancer.Name)
	assert.Equal(t, "uid-1", balancer.Labels[hetzner.OwnerLabel])
}

func TestLegacyNameIsTriedBeforeTheName(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	legacy := h.fake.AddBalancer(unlabelled("web", targetsOf("198.51.100.1")...))
	current := h.fake.AddBalancer(unlabelled("web.shop", targetsOf("198.51.100.1")...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, "uid-1", h.balancer(t, legacy).Labels[hetzner.OwnerLabel])
	assert.Empty(t, mutationsOn(h, current))
}

func TestBalancerUnderTheNameLabelledForAnotherServiceIsForeignAndNamesItsOwner(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	id := h.fake.AddBalancer(owned("uid-2", targetsOf("198.51.100.1")...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	requireClass(t, err, hetzner.ErrForeignBalancer)

	owner, ok := hetzner.ForeignOwner(err)
	assert.True(t, ok)
	assert.Equal(t, "uid-2", owner)
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, "uid-2", h.balancer(t, id).Labels[hetzner.OwnerLabel])
}

func TestBalancerUnderTheLegacyNameLabelledForAnotherServiceIsSkipped(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-2", targetsOf("198.51.100.1")...)
	seed.Name = "web"
	foreign := h.fake.AddBalancer(seed)

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.NotEqual(t, foreign, result.Balancer.ID)
	assert.Equal(t, "web.shop", result.Balancer.Name)
	assert.Empty(t, mutationsOn(h, foreign))
	assert.Equal(t, "uid-2", h.balancer(t, foreign).Labels[hetzner.OwnerLabel])
}

func TestBalancerWithServerOrLabelSelectorTargetsIsNotAdopted(t *testing.T) {
	t.Parallel()

	for name, other := range map[string]schema.LoadBalancerTarget{
		"server":         fakehcloud.ServerTarget(42),
		"label selector": fakehcloud.LabelSelectorTarget("role=edge"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.fake.AddBalancer(unlabelled("web.shop", fakehcloud.IPTarget("198.51.100.1"), other))

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

			requireClass(t, err, hetzner.ErrUnrecognisedBalancer)
			assert.Empty(t, h.fake.Mutations())
		})
	}
}

func TestBalancerWhoseTargetsAreNotNodesOfTheServiceIsNotAdopted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(unlabelled("web.shop", targetsOf("192.0.2.10", "192.0.2.11")...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	requireClass(t, err, hetzner.ErrUnrecognisedBalancer)
	assert.Empty(t, h.fake.Mutations())
}

// Skipping the legacy balancer here would create a second balancer with a
// new address while the service only waits for its pods.
func TestUnlabelledBalancerIsNotAdoptedOrSkippedWhileTheServiceHasNoNodes(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"web", "web.shop"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.fake.AddBalancer(unlabelled(name, targetsOf("198.51.100.1")...))

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) { s.Targets = nil }))

			requireClass(t, err, hetzner.ErrBalancerUnrecognisableWithoutNodes)
			assert.Empty(t, h.fake.Mutations())
		})
	}
}

func TestUnrecognisedBalancerUnderTheLegacyNameIsSkipped(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	legacy := h.fake.AddBalancer(unlabelled("web", fakehcloud.ServerTarget(42)))

	result, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, "web.shop", result.Balancer.Name)
	assert.Empty(t, mutationsOn(h, legacy))
	assert.Empty(t, h.balancer(t, legacy).Labels)
}

func TestTwoBalancersUnderTheNameAreAnErrorAndGetNoChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(unlabelled("web.shop", targetsOf("198.51.100.1")...))
	h.fake.AddBalancer(unlabelled("web.shop", targetsOf("198.51.100.2")...))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Contains(t, err.Error(), "web.shop")
	assert.Empty(t, h.fake.Mutations())
}

// The API ignores an empty name filter and lists every balancer.
func TestEmptyNameNeverAdoptsTheBalancersAnEmptyNameFilterLists(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	other := h.fake.AddBalancer(unlabelled("other", targetsOf("198.51.100.1")...))

	_, _ = h.client.Reconcile(t.Context(), newSpec("uid-1", func(s *hetzner.Spec) {
		s.Name = ""
		s.LegacyName = ""
	}))

	lookedUpByName := slices.ContainsFunc(h.fake.Journal(), func(r fakehcloud.Request) bool {
		return r.Method == http.MethodGet && r.Path == "/load_balancers" && !r.Query.Has("label_selector")
	})
	require.True(t, lookedUpByName, "the empty name was looked up, so the API listed every balancer")
	assert.Empty(t, mutationsOn(h, other))
	assert.Empty(t, h.balancer(t, other).Labels)
}

func TestExistingBalancerIsNeverRenamedOrMoved(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	seed := owned("uid-1", targetsOf("198.51.100.1", "198.51.100.2")...)
	seed.Name = "old-name"
	seed.Location.Name = "fsn1"
	id := h.fake.AddBalancer(seed)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Empty(t, h.fake.Mutations())

	balancer := h.balancer(t, id)
	assert.Equal(t, "old-name", balancer.Name)
	assert.Equal(t, "fsn1", balancer.Location.Name)
}

func TestTwoServicesNeverShareABalancer(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-2"))

	requireClass(t, err, hetzner.ErrForeignBalancer)
	assert.Empty(t, h.fake.Mutations())
	assert.Equal(t, "uid-1", h.only(t).Labels[hetzner.OwnerLabel])
}

func TestReleaseDeletesEveryBalancerLabelledWithTheServiceUID(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	first := owned("uid-1")
	first.Name = "first"
	second := owned("uid-1")
	second.Name = "second"
	h.fake.AddBalancer(first)
	h.fake.AddBalancer(second)
	foreign := h.fake.AddBalancer(owned("uid-2"))
	stranger := h.fake.AddBalancer(unlabelled("web", targetsOf("198.51.100.1")...))

	require.NoError(t, h.release(t, "uid-1"))

	all := h.fake.Balancers()
	remaining := make([]int64, 0, len(all))

	for _, balancer := range all {
		remaining = append(remaining, balancer.ID)
	}

	assert.Equal(t, []int64{foreign, stranger}, remaining)
}

func TestReleaseDeletesLabelledBalancersPastTheFirstPageOfTheList(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	for i := range 51 {
		seed := owned("uid-1")
		seed.Name = "web-" + strconv.Itoa(i)
		h.fake.AddBalancer(seed)
	}

	require.NoError(t, h.release(t, "uid-1"))

	assert.Empty(t, h.fake.Balancers())
}

func TestReleaseWithoutABalancerSucceeds(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	require.NoError(t, h.release(t, "uid-1"))
	assert.Empty(t, h.fake.Mutations())
}

func TestReleaseNeverLooksUpOrDeletesABalancerByName(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(unlabelled("web.shop", targetsOf("198.51.100.1")...))
	h.fake.AddBalancer(unlabelled("web", targetsOf("198.51.100.1")...))

	require.NoError(t, h.release(t, "uid-1"))

	assert.NotEmpty(t, h.fake.Journal())

	for _, request := range h.fake.Journal() {
		assert.False(t, request.Query.Has("name"), "%s %s", request.Method, request.Path)
	}

	assert.Empty(t, h.fake.Mutations())
	assert.Len(t, h.fake.Balancers(), 2)
}

func TestReleaseStillDeletesTheOtherBalancersWhenOneCannotBeDeleted(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	protected := owned("uid-1")
	protected.Name = "protected"
	protected.Protection.Delete = true
	kept := h.fake.AddBalancer(protected)
	h.fake.AddBalancer(owned("uid-1"))

	err := h.release(t, "uid-1")

	require.Error(t, err)
	assert.Equal(t, kept, h.only(t).ID)
}

func TestReleaseStopsAtTheRateLimitWithoutTryingTheOtherBalancers(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	first := h.fake.AddBalancer(owned("uid-1"))
	second := owned("uid-1")
	second.Name = "second-balancer"
	h.fake.AddBalancer(second)
	h.fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodDelete, balancerPath(first)),
		Times:  1,
		Status: http.StatusTooManyRequests,
		Code:   "rate_limit_exceeded",
		Header: rateLimitHeaders,
	})

	err := h.release(t, "uid-1")
	requireClass(t, err, hetzner.ErrRateLimited)
	assert.NotContains(t, err.Error(), "second-balancer")
}

package hetzner_test

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// countCalls returns how many requests of the journal are method on a path
// ending in pathSuffix.
func countCalls(h *harness, method, pathSuffix string) int {
	return len(slices.DeleteFunc(h.fake.Journal(), func(r fakehcloud.Request) bool {
		return !fakehcloud.Call(method, pathSuffix)(r)
	}))
}

// roundRobin seeds a balancer of uid-1 that differs from newSpec only in
// its algorithm, so a reconcile makes exactly one mutating call.
func roundRobin(h *harness) int64 {
	seed := owned("uid-1", targetsOf(nodes...)...)
	seed.Algorithm.Type = "round_robin"

	return h.fake.AddBalancer(seed)
}

var temporary = map[string]int{
	"locked":            http.StatusLocked,
	"conflict":          http.StatusConflict,
	"robot_unavailable": http.StatusServiceUnavailable,
	"server_error":      http.StatusInternalServerError,
	"bad_gateway":       http.StatusBadGateway,
}

func TestTemporaryErrorsAreRetriedTwiceAfterOneAndTwoSeconds(t *testing.T) {
	t.Parallel()

	for code, status := range temporary {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			roundRobin(h)
			h.fake.Fail(fault(http.MethodPost, "/actions/change_algorithm", code, status, 2))

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
			require.NoError(t, err)

			assert.Equal(t, 3, countCalls(h, http.MethodPost, "/actions/change_algorithm"))
			assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, h.clock.Sleeps())
		})
	}
}

func TestTemporaryErrorIsGivenUpAfterTwoRetries(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	roundRobin(h)
	h.fake.Fail(fault(http.MethodPost, "/actions/change_algorithm", "locked", http.StatusLocked, 0))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.Error(t, err)
	assert.Equal(t, 3, countCalls(h, http.MethodPost, "/actions/change_algorithm"))
	assert.Equal(t, []time.Duration{time.Second, 2 * time.Second}, h.clock.Sleeps())
}

func TestCreateLabelUpdateAndDeleteAreRetriedOnTemporaryErrors(t *testing.T) {
	t.Parallel()

	t.Run("create", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		h.fake.Fail(fault(http.MethodPost, "/load_balancers", "locked", http.StatusLocked, 2))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
		require.NoError(t, err)

		assert.Equal(t, "uid-1", h.only(t).Labels[hetzner.OwnerLabel])
		assert.Equal(t, 3, countCalls(h, http.MethodPost, "/load_balancers"))
	})

	t.Run("label update", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		id := h.fake.AddBalancer(unlabelled("web.shop", targetsOf(nodes...)...))
		h.fake.Fail(fault(http.MethodPut, balancerPath(id), "conflict", http.StatusConflict, 2))

		_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
		require.NoError(t, err)

		assert.Equal(t, "uid-1", h.only(t).Labels[hetzner.OwnerLabel])
		assert.Equal(t, 3, countCalls(h, http.MethodPut, balancerPath(id)))
	})

	t.Run("delete", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		id := h.fake.AddBalancer(owned("uid-1"))
		h.fake.Fail(fault(http.MethodDelete, balancerPath(id), "robot_unavailable", http.StatusServiceUnavailable, 2))

		require.NoError(t, h.release(t, "uid-1"))

		assert.Empty(t, h.fake.Balancers())
		assert.Equal(t, 3, countCalls(h, http.MethodDelete, balancerPath(id)))
	})
}

func TestActionPollsAreRetriedOnTemporaryErrors(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	roundRobin(h)
	h.fake.KeepActionsRunning(1)
	h.fake.Fail(fault(http.MethodGet, "/actions", "robot_unavailable", http.StatusServiceUnavailable, 1))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)

	assert.Equal(t, []time.Duration{time.Second}, h.clock.Sleeps())
	assert.Equal(t, 1, countCalls(h, http.MethodPost, "/actions/change_algorithm"), "only the poll is repeated")
	assert.Equal(t, 2, countCalls(h, http.MethodGet, "/actions"))
}

// A proxy in front of the API answers without the API's JSON error.
func TestServerErrorsWithoutAJSONBodyAreRetriedToo(t *testing.T) {
	t.Parallel()

	for name, path := range map[string]string{"label lookup": "/load_balancers", "action poll": "/actions"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			roundRobin(h)
			h.fake.KeepActionsRunning(1)
			h.fake.Fail(fakehcloud.Fault{
				Match:  fakehcloud.Call(http.MethodGet, path),
				Times:  1,
				Status: http.StatusBadGateway,
				Body:   "<html>502 Bad Gateway</html>",
			})

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
			require.NoError(t, err)

			assert.Equal(t, []time.Duration{time.Second}, h.clock.Sleeps())
		})
	}
}

func TestClientErrorsWithoutAJSONBodyAreNotRetried(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodGet, "/load_balancers"),
		Status: http.StatusNotFound,
		Body:   "<html>404 Not Found</html>",
	})

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	require.ErrorIs(t, err, hcloud.ErrStatusCode, "the answer carried no API error")
	assert.Equal(t, 1, countCalls(h, http.MethodGet, "/load_balancers"))
	assert.Empty(t, h.clock.Sleeps())
}

func TestPermanentErrorsAreNotRetried(t *testing.T) {
	t.Parallel()

	for code, status := range map[string]int{
		"invalid_input":           http.StatusBadRequest,
		"protected":               http.StatusForbidden,
		"resource_limit_exceeded": http.StatusForbidden,
		"not_found":               http.StatusNotFound,
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			roundRobin(h)
			h.fake.Fail(fault(http.MethodPost, "/actions/change_algorithm", code, status, 0))

			_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

			require.Error(t, err)
			assert.Contains(t, err.Error(), code)
			assert.Equal(t, 1, countCalls(h, http.MethodPost, "/actions/change_algorithm"))
			assert.Empty(t, h.clock.Sleeps())
		})
	}
}

func rateLimited(h *harness) {
	h.fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodPost, "/actions/change_algorithm"),
		Times:  1,
		Status: http.StatusTooManyRequests,
		Code:   "rate_limit_exceeded",
		Header: rateLimitHeaders,
	})
}

func TestA429AbortsTheReconcileAtOnceWithThePauseOfTheRateLimit(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	roundRobin(h)
	rateLimited(h)

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))

	requireClass(t, err, hetzner.ErrRateLimited)

	pause, ok := hetzner.RetryAfter(err)
	assert.True(t, ok)
	assert.Equal(t, time.Minute, pause)

	journal := calls(h.fake.Journal())
	assert.True(t, strings.HasSuffix(journal[len(journal)-1], "/actions/change_algorithm"), "nothing is sent after the 429: %v", journal)
	assert.Equal(t, 1, countCalls(h, http.MethodPost, "/actions/change_algorithm"))
	assert.Empty(t, h.clock.Sleeps())
}

func TestNoRequestReachesHetznerWhileTheRateLimitPauseLasts(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	roundRobin(h)
	rateLimited(h)
	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	requireClass(t, err, hetzner.ErrRateLimited)

	h.clock.Advance(20 * time.Second)
	h.fake.ResetJournal()

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-1"))
	requireClass(t, err, hetzner.ErrRateLimited)

	pause, ok := hetzner.RetryAfter(err)
	assert.True(t, ok)
	assert.Equal(t, 40*time.Second, pause)

	err = h.release(t, "uid-2")
	requireClass(t, err, hetzner.ErrRateLimited)

	_, err = h.client.MaxTargets(t.Context(), "lb31")
	requireClass(t, err, hetzner.ErrRateLimited)

	assert.Empty(t, h.fake.Journal())

	h.clock.Advance(40 * time.Second)

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.NoError(t, err)
}

func TestRequestsNameTheApplicationAndItsVersion(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	client := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithVersion("1.2.3"))
	_, err := client.MaxTargets(t.Context(), "lb11")
	require.NoError(t, err)

	journal := fake.Journal()
	require.Len(t, journal, 1)
	assert.Contains(t, journal[0].UserAgent, "go-robotlb/1.2.3")
}

func TestRequestsAreCountedInTheMetricsRegistry(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	registry := prometheus.NewRegistry()
	client := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithMetrics(registry))
	_, err := client.MaxTargets(t.Context(), "lb11")
	require.NoError(t, err)

	families, err := registry.Gather()
	require.NoError(t, err)

	names := make([]string, 0, len(families))
	for _, family := range families {
		names = append(names, family.GetName())
	}

	assert.Contains(t, names, "hcloud_api_requests_total")
}

func TestHetznerTokenIsNeverInErrorsOrLogs(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	failures := make([]error, 0, 5)

	h.fake.AddBalancer(owned("uid-2"))
	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	requireClass(t, err, hetzner.ErrForeignBalancer)
	failures = append(failures, err)

	_, err = h.client.Reconcile(t.Context(), newSpec("uid-3", func(s *hetzner.Spec) { s.Name = "fresh"; s.Network = "missing" }))
	require.Error(t, err)
	failures = append(failures, err)

	h.fake.Fail(fault(http.MethodDelete, "", "protected", http.StatusForbidden, 1))
	err = h.release(t, "uid-2")
	require.Error(t, err)
	failures = append(failures, err)

	h.fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodPost, "/actions/add_target"),
		Times:  1,
		Status: http.StatusForbidden,
		Code:   "ip_not_owned",
	})
	_, err = h.client.Reconcile(t.Context(), newSpec("uid-4", func(s *hetzner.Spec) { s.Name = "other" }))
	require.NoError(t, err)
	require.Contains(t, h.logs.String(), "ip_not_owned", "the rejected target was logged")

	h.fake.Fail(fakehcloud.Fault{Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Header: rateLimitHeaders, Times: 1})
	_, err = h.client.MaxTargets(t.Context(), "lb31")
	requireClass(t, err, hetzner.ErrRateLimited)
	failures = append(failures, err)

	// Nothing can listen on port 0, so the dial fails at once.
	unreachable := hetzner.New(token, hetzner.WithEndpoint("http://127.0.0.1:0"), hetzner.WithLogger(slog.New(slog.NewJSONHandler(h.logs, nil))))
	_, err = unreachable.Reconcile(t.Context(), newSpec("uid-1"))
	require.Error(t, err)
	failures = append(failures, err)

	for _, err := range failures {
		assert.NotContains(t, err.Error(), token)
		assert.NotContains(t, fmt.Sprintf("%+v", err), token)
	}

	assert.NotContains(t, h.logs.String(), token)
}

func TestCreateWhoseActionPollIsRefusedIsAnErrorAndGoesNoFurther(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.KeepActionsRunning(1)
	h.fake.Fail(fault(http.MethodGet, "/actions", "forbidden", http.StatusForbidden, 1))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "create load balancer")
	assert.Equal(t, []string{"POST /load_balancers"}, commands(h.fake.Journal()))
}

// Without the target limit of the type nothing can be planned, so no
// target is removed or added.
func TestExistingBalancerIsLeftAsItIsWhenTheTypeLookupFails(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.fake.AddBalancer(owned("uid-1", targetsOf(nodes...)...))
	h.fake.Fail(fault(http.MethodGet, "/load_balancer_types", "forbidden", http.StatusForbidden, 0))

	_, err := h.client.Reconcile(t.Context(), newSpec("uid-1"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden")
	assert.Empty(t, h.fake.Mutations())
}

// A request cut short by its context names the URL it went for, which
// shows where a client without an endpoint sends its requests.
func TestClientWithoutAnEndpointCallsThePublicAPI(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := hetzner.New(token).MaxTargets(ctx, "lb11")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "https://api.hetzner.cloud/v1/")
}

func TestRequestTimeoutIsThirtySecondsByDefault(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 30*time.Second, hetzner.RequestTimeout())
	assert.Equal(t, time.Second, hetzner.RequestTimeout(hetzner.WithRequestTimeout(time.Second)))
}

// An answer that never comes must not hold the reconcile, and with it the
// Service's work queue, for good.
func TestAnswerThatNeverComesFailsTheRequestAtTheTimeout(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	// Cleanups run last first: the hanging connections go before Close
	// waits for them.
	t.Cleanup(server.CloseClientConnections)

	client := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithRequestTimeout(50*time.Millisecond))
	done := make(chan error, 1)

	go func() {
		_, err := client.MaxTargets(context.WithoutCancel(t.Context()), "lb11")
		done <- err
	}()

	select {
	case err := <-done:
		var netErr net.Error

		require.ErrorAs(t, err, &netErr)
		assert.True(t, netErr.Timeout(), "the request failed, but not by its timeout: %v", err)
	case <-time.After(5 * time.Second):
		assert.Fail(t, "the request was still waiting after 5 seconds")
	}
}

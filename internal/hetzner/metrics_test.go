package hetzner_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// gathered returns the value of each metric registry gathers, by name.
func gathered(t *testing.T, registry *prometheus.Registry) map[string]float64 {
	t.Helper()

	families, err := registry.Gather()
	require.NoError(t, err)

	values := map[string]float64{}

	for _, family := range families {
		for _, metric := range family.GetMetric() {
			switch {
			case metric.GetGauge() != nil:
				values[family.GetName()] = metric.GetGauge().GetValue()
			case metric.GetCounter() != nil:
				values[family.GetName()] = metric.GetCounter().GetValue()
			}
		}
	}

	return values
}

// typesRateLimited answers the next request for balancer types with a 429
// that reports perHour requests an hour.
func typesRateLimited(perHour string) fakehcloud.Fault {
	return fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodGet, "/load_balancer_types"),
		Times:  1,
		Status: http.StatusTooManyRequests,
		Code:   "rate_limit_exceeded",
		Header: http.Header{"Ratelimit-Limit": {perHour}, "Ratelimit-Remaining": {"0"}},
	}
}

// The rate limit metrics go to the registry the client's other metrics go
// to, and follow the headers of Hetzner's answers.
func TestClientExportsTheRateLimitMetricsInItsMetricsRegistry(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	clock := fakehcloud.NewClock(start)
	registry := prometheus.NewRegistry()
	client := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithClock(clock), hetzner.WithMetrics(registry))
	fake.Fail(fakehcloud.Fault{
		Match:  fakehcloud.Call(http.MethodGet, "/load_balancer_types"),
		Times:  1,
		Status: http.StatusTooManyRequests,
		Code:   "rate_limit_exceeded",
		Header: http.Header{
			"Ratelimit-Limit":     {"3600"},
			"Ratelimit-Remaining": {"0"},
			"Ratelimit-Reset":     {strconv.FormatInt(start.Unix()+3600, 10)},
		},
	})

	_, err := client.MaxTargets(t.Context(), "lb11")
	requireClass(t, err, hetzner.ErrRateLimited)

	values := gathered(t, registry)
	assert.Contains(t, values, "hcloud_api_requests_total")
	assert.InDelta(t, 3600, values["robotlb_hetzner_ratelimit_limit"], 0)
	require.Contains(t, values, "robotlb_hetzner_ratelimit_remaining")
	assert.Zero(t, values["robotlb_hetzner_ratelimit_remaining"])
	assert.InDelta(t, 1, values["robotlb_hetzner_ratelimit_gate_closed"], 0)
	assert.InDelta(t, 60, values["robotlb_hetzner_ratelimit_pause_seconds"], 0)
	assert.InDelta(t, 1, values["robotlb_hetzner_ratelimit_exceeded_total"], 0)
}

// Two clients in one process can share the controller's registry; the
// second cannot register the same metrics, logs that, and still works,
// while the registry keeps exporting the first one's.
func TestDuplicateMetricsRegistrationIsLoggedAndTheClientStillWorks(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	registry := prometheus.NewRegistry()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))

	first := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithMetrics(registry), hetzner.WithLogger(logger))
	assert.Empty(t, logs.String(), "the first registration succeeds")

	second := hetzner.New(token, hetzner.WithEndpoint(server.URL), hetzner.WithMetrics(registry), hetzner.WithLogger(logger))
	assert.Contains(t, logs.String(), "rate limit metrics")

	limit, err := second.MaxTargets(t.Context(), "lb11")
	require.NoError(t, err)
	assert.Equal(t, 25, limit)

	fake.Fail(typesRateLimited("3600"))
	_, err = first.MaxTargets(t.Context(), "lb11")
	requireClass(t, err, hetzner.ErrRateLimited)

	fake.Fail(typesRateLimited("7200"))
	_, err = second.MaxTargets(t.Context(), "lb21")
	requireClass(t, err, hetzner.ErrRateLimited)

	values := gathered(t, registry)
	assert.InDelta(t, 3600, values["robotlb_hetzner_ratelimit_limit"], 0, "the second client's answers reached the first one's metrics")
	assert.InDelta(t, 1, values["robotlb_hetzner_ratelimit_exceeded_total"], 0, "the second client's 429 was counted")
}

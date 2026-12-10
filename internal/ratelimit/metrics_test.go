package ratelimit_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/ratelimit"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

const (
	remainingMetric = "robotlb_hetzner_ratelimit_remaining"
	limitMetric     = "robotlb_hetzner_ratelimit_limit"
	closedMetric    = "robotlb_hetzner_ratelimit_gate_closed"
	pauseMetric     = "robotlb_hetzner_ratelimit_pause_seconds"
	limitedMetric   = "robotlb_hetzner_ratelimit_exceeded_total"
)

// metrics returns the value of each metric registry gathers, by name.
func metrics(t *testing.T, registry *prometheus.Registry) map[string]float64 {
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

// registered returns a gate whose transport answers with respond, its
// clock and the registry its metrics are in.
func registered(t *testing.T, respond func(*http.Request) *http.Response) (*ratelimit.Gate, *fakehcloud.Clock, *prometheus.Registry) {
	t.Helper()

	clock := fakehcloud.NewClock(start)
	gate := ratelimit.New(&transport{respond: respond}, clock.Now)
	registry := prometheus.NewRegistry()
	require.NoError(t, gate.Register(registry))

	return gate, clock, registry
}

func TestGateExportsTheLimitAndRemainingRequestsOfTheLatestAnswer(t *testing.T) {
	t.Parallel()

	answers := []map[string]string{
		{"RateLimit-Limit": "3600", "RateLimit-Remaining": "3599"},
		{"RateLimit-Limit": "3600", "RateLimit-Remaining": "3598"},
		nil,
	}
	gate, _, registry := registered(t, func(*http.Request) *http.Response {
		header := answers[0]
		answers = answers[1:]

		return answer(http.StatusOK, header)
	})

	_, err := send(t, gate)
	require.NoError(t, err)

	values := metrics(t, registry)
	assert.InDelta(t, 3600, values[limitMetric], 0)
	assert.InDelta(t, 3599, values[remainingMetric], 0)

	_, err = send(t, gate)
	require.NoError(t, err)
	assert.InDelta(t, 3598, metrics(t, registry)[remainingMetric], 0)

	_, err = send(t, gate)
	require.NoError(t, err)

	values = metrics(t, registry)
	assert.InDelta(t, 3600, values[limitMetric], 0, "an answer without the headers keeps the last values")
	assert.InDelta(t, 3598, values[remainingMetric], 0, "an answer without the headers keeps the last values")
}

func TestGateExportsWhetherItIsClosedAndThePauseLeft(t *testing.T) {
	t.Parallel()

	status := http.StatusOK
	gate, clock, registry := registered(t, func(*http.Request) *http.Response {
		if status == http.StatusOK {
			return answer(status, map[string]string{"RateLimit-Limit": "3600", "RateLimit-Remaining": "5"})
		}

		return answer(status, limit("3600"))
	})

	values := metrics(t, registry)
	for _, name := range []string{remainingMetric, limitMetric, closedMetric, pauseMetric, limitedMetric} {
		require.Contains(t, values, name, "exported before the first answer")
		assert.Zero(t, values[name], "%s before the first answer", name)
	}

	_, err := send(t, gate)
	require.NoError(t, err)
	require.InDelta(t, 5, metrics(t, registry)[remainingMetric], 0, "the answer before the 429")

	status = http.StatusTooManyRequests
	_, err = send(t, gate)
	require.NoError(t, err)

	values = metrics(t, registry)
	assert.InDelta(t, 1, values[closedMetric], 0)
	assert.InDelta(t, 60, values[pauseMetric], 0)
	require.Contains(t, values, remainingMetric)
	assert.Zero(t, values[remainingMetric], "the 429 says no request is left")

	clock.Advance(15 * time.Second)
	assert.InDelta(t, 45, metrics(t, registry)[pauseMetric], 0)

	clock.Advance(45 * time.Second)

	values = metrics(t, registry)
	assert.Zero(t, values[closedMetric])
	assert.Zero(t, values[pauseMetric])
}

func TestGateCountsEvery429ButNoRequestItHoldsBack(t *testing.T) {
	t.Parallel()

	status := http.StatusOK
	gate, clock, registry := registered(t, func(*http.Request) *http.Response {
		return answer(status, limit("3600"))
	})

	_, err := send(t, gate)
	require.NoError(t, err)
	assert.Zero(t, metrics(t, registry)[limitedMetric], "an answer other than 429")

	status = http.StatusTooManyRequests
	_, err = send(t, gate)
	require.NoError(t, err)
	assert.InDelta(t, 1, metrics(t, registry)[limitedMetric], 0)

	_, err = send(t, gate)
	require.Error(t, err, "the closed gate holds the request back")
	assert.InDelta(t, 1, metrics(t, registry)[limitedMetric], 0, "a request held back got no 429")

	clock.Advance(time.Minute)

	_, err = send(t, gate)
	require.NoError(t, err)
	assert.InDelta(t, 2, metrics(t, registry)[limitedMetric], 0)
}

package ratelimit_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/ratelimit"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

var start = time.Date(2026, time.December, 9, 12, 0, 0, 0, time.UTC)

// transport counts the requests that reach it and answers each with
// respond.
type transport struct {
	calls   atomic.Int32
	respond func(*http.Request) *http.Response
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.calls.Add(1)

	return t.respond(req), nil
}

func answer(status int, header map[string]string) *http.Response {
	resp := &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"rate_limit_exceeded","message":"limit"}}`)),
	}
	for key, value := range header {
		resp.Header.Set(key, value)
	}

	return resp
}

func limit(perHour string) map[string]string {
	return map[string]string{
		"RateLimit-Limit":     perHour,
		"RateLimit-Remaining": "0",
		"RateLimit-Reset":     strconv.FormatInt(start.Add(time.Hour).Unix(), 10),
	}
}

// send sends a request through gate and returns the status it got, or the
// error the gate refused it with.
func send(t *testing.T, gate *ratelimit.Gate) (int, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://hetzner.invalid/load_balancers", nil)
	require.NoError(t, err)

	resp, err := gate.RoundTrip(req)
	if err != nil {
		return 0, err //nolint:wrapcheck // the tests inspect the gate's own error
	}

	require.NoError(t, resp.Body.Close())

	return resp.StatusCode, nil
}

// closeWith sends one request through a new gate whose transport answers
// 429 with header, and returns the gate, its clock and its transport.
func closeWith(t *testing.T, header map[string]string) (*ratelimit.Gate, *fakehcloud.Clock, *transport) {
	t.Helper()

	clock := fakehcloud.NewClock(start)
	next := &transport{respond: func(*http.Request) *http.Response { return answer(http.StatusTooManyRequests, header) }}
	gate := ratelimit.New(next, clock.Now)

	status, err := send(t, gate)
	require.NoError(t, err)
	require.Equal(t, http.StatusTooManyRequests, status, "the 429 that closes the gate is passed on")

	return gate, clock, next
}

func TestGateClosesOnA429AndFailsLaterRequestsWithoutSendingThem(t *testing.T) {
	t.Parallel()

	gate, _, next := closeWith(t, limit("3600"))

	_, err := send(t, gate)

	var closed *ratelimit.ClosedError
	require.ErrorAs(t, err, &closed)
	assert.Equal(t, time.Minute, closed.Remaining)
	assert.Equal(t, int32(1), next.calls.Load(), "only the request that got the 429 was sent")
}

func TestGateOpensAgainOnceThePauseHasPassed(t *testing.T) {
	t.Parallel()

	gate, clock, next := closeWith(t, limit("3600"))
	next.respond = func(*http.Request) *http.Response { return answer(http.StatusOK, nil) }

	clock.Advance(59 * time.Second)
	assert.Equal(t, time.Second, gate.Remaining())
	_, err := send(t, gate)
	require.Error(t, err)

	clock.Advance(time.Second)
	assert.Zero(t, gate.Remaining())
	status, err := send(t, gate)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, int32(2), next.calls.Load())
}

// hcloud-go retries a 429 on its own; behind a closed gate the retries
// must not reach Hetzner.
func TestHCloudRetriesSendNothingWhileTheGateIsClosed(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)

		for key, value := range limit("3600") {
			w.Header().Set(key, value)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"code":"rate_limit_exceeded","message":"limit"}}`)
	}))
	t.Cleanup(server.Close)

	clock := fakehcloud.NewClock(start)
	client := hcloud.NewClient(
		hcloud.WithEndpoint(server.URL),
		hcloud.WithHTTPClient(&http.Client{Transport: ratelimit.New(http.DefaultTransport, clock.Now)}),
		hcloud.WithRetryOpts(hcloud.RetryOpts{BackoffFunc: hcloud.ConstantBackoff(0), MaxRetries: 5}),
	)

	_, err := client.LoadBalancer.All(t.Context())
	require.Error(t, err)

	var closed *ratelimit.ClosedError
	require.ErrorAs(t, err, &closed, "a retry was refused by the gate")

	_, err = client.LoadBalancer.All(t.Context())
	require.ErrorAs(t, err, &closed)

	assert.Equal(t, int32(1), hits.Load(), "only the first request reached the API")
}

func TestPauseWaitsForSixtyRequestsOfTheHourlyBudget(t *testing.T) {
	t.Parallel()

	for perHour, want := range map[string]time.Duration{
		"3600": time.Minute,
		"7200": 30 * time.Second,
		"1800": 2 * time.Minute,
	} {
		gate, _, _ := closeWith(t, limit(perHour))

		assert.Equal(t, want, gate.Remaining(), "RateLimit-Limit %s", perHour)
	}
}

func TestPauseStaysBetweenTenSecondsAndSixteenMinutes(t *testing.T) {
	t.Parallel()

	for perHour, want := range map[string]time.Duration{
		"1000000": 10 * time.Second,
		"60":      16 * time.Minute,
	} {
		gate, _, _ := closeWith(t, limit(perHour))

		assert.Equal(t, want, gate.Remaining(), "RateLimit-Limit %s", perHour)
	}
}

// RateLimit-Reset is when the whole hourly budget is back; waiting for it
// would stall every service for up to an hour.
func TestPauseIsNotTheTimeUntilRateLimitReset(t *testing.T) {
	t.Parallel()

	header := limit("3600")
	header["RateLimit-Reset"] = strconv.FormatInt(start.Add(50*time.Minute).Unix(), 10)

	gate, _, _ := closeWith(t, header)

	assert.Equal(t, time.Minute, gate.Remaining())
}

func TestPauseWithoutUsableHeadersStartsAtAMinuteAndDoublesPerClosureUpToSixteenMinutes(t *testing.T) {
	t.Parallel()

	for _, header := range []map[string]string{
		nil,
		{"RateLimit-Limit": "lots"},
		{"RateLimit-Limit": "0"},
		{"RateLimit-Limit": "-3600"},
	} {
		gate, clock, _ := closeWith(t, header)

		for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 16 * time.Minute} {
			require.Equal(t, want, gate.Remaining(), "headers %v", header)

			clock.Advance(want)

			_, err := send(t, gate)
			require.NoError(t, err)
		}
	}
}

func TestFallbackPauseStartsShortAgainAfterAQuietPeriodAsLongAsTheLastPause(t *testing.T) {
	t.Parallel()

	gate, clock, _ := closeWith(t, nil)
	clock.Advance(time.Minute)
	_, err := send(t, gate)
	require.NoError(t, err)
	require.Equal(t, 2*time.Minute, gate.Remaining())

	clock.Advance(2*time.Minute + 2*time.Minute)
	_, err = send(t, gate)
	require.NoError(t, err)

	assert.Equal(t, time.Minute, gate.Remaining())
}

func TestFallbackPauseKeepsDoublingWithinAQuietPeriodShorterThanTheLastPause(t *testing.T) {
	t.Parallel()

	gate, clock, _ := closeWith(t, nil)
	clock.Advance(time.Minute)
	_, err := send(t, gate)
	require.NoError(t, err)
	require.Equal(t, 2*time.Minute, gate.Remaining())

	clock.Advance(2*time.Minute + 2*time.Minute - time.Second)
	_, err = send(t, gate)
	require.NoError(t, err)

	assert.Equal(t, 4*time.Minute, gate.Remaining())
}

// A request sent before the gate closed can come back with a 429 after it.
func TestA429ThatArrivesWhileTheGateIsClosedDoesNotLengthenThePause(t *testing.T) {
	t.Parallel()

	clock := fakehcloud.NewClock(start)
	entered := make(chan struct{})
	release := make(chan struct{})
	next := &transport{respond: func(req *http.Request) *http.Response {
		if req.Header.Get("X-Slow") == "" {
			return answer(http.StatusTooManyRequests, limit("3600"))
		}

		close(entered)
		<-release

		return answer(http.StatusTooManyRequests, limit("36"))
	}}
	gate := ratelimit.New(next, clock.Now)

	var wg sync.WaitGroup

	wg.Go(func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://hetzner.invalid/networks", nil)
		if !assert.NoError(t, err) {
			return
		}

		req.Header.Set("X-Slow", "1")

		resp, err := gate.RoundTrip(req)
		if assert.NoError(t, err) {
			assert.NoError(t, resp.Body.Close())
		}
	})

	<-entered

	_, err := send(t, gate)
	require.NoError(t, err)
	clock.Advance(10 * time.Second)
	close(release)
	wg.Wait()

	assert.Equal(t, 50*time.Second, gate.Remaining())
}

func TestSpreadAddsADeterministicDelayBelowAQuarterOfTheWait(t *testing.T) {
	t.Parallel()

	wait := time.Minute
	seen := map[time.Duration]bool{}

	for i := range 200 {
		key := "shop/web-" + strconv.Itoa(i)
		got := ratelimit.Spread(wait, key)

		assert.GreaterOrEqual(t, got, wait, key)
		assert.Less(t, got, wait+wait/4, key)
		assert.Equal(t, got, ratelimit.Spread(wait, key), "the delay of a key never changes")

		seen[got] = true
	}

	assert.Greater(t, len(seen), 150, "keys resume at different times")
	assert.Zero(t, ratelimit.Spread(0, "shop/web"))
}

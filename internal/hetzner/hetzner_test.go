package hetzner_test

import (
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hetznercloud/hcloud-go/v2/hcloud"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
)

// The stub tests below pin the stubs until the Hetzner layer lands; the
// pull request that implements a method replaces its stub test with tests
// of the behaviour the test name states.

func TestReconcileFindsAdoptsOrCreatesTheBalancerAndConvergesIt_NotImplemented(t *testing.T) {
	t.Parallel()

	_, err := hetzner.New(hcloud.NewClient()).Reconcile(t.Context(), &hetzner.Spec{ServiceUID: "uid-1"})

	assert.True(t, errors.Is(err, hetzner.ErrNotImplemented), "%v", err)
}

func TestReleaseDeletesEveryBalancerLabelledWithTheServiceUID_NotImplemented(t *testing.T) {
	t.Parallel()

	err := hetzner.New(hcloud.NewClient()).Release(t.Context(), "uid-1")

	assert.True(t, errors.Is(err, hetzner.ErrNotImplemented), "%v", err)
}

func TestMaxTargetsReturnsTheTargetLimitOfTheBalancerType_NotImplemented(t *testing.T) {
	t.Parallel()

	_, err := hetzner.New(hcloud.NewClient()).MaxTargets(t.Context(), "lb11")

	assert.True(t, errors.Is(err, hetzner.ErrNotImplemented), "%v", err)
}

func TestParseAlgorithmAcceptsRoundRobinAndLeastConnections(t *testing.T) {
	t.Parallel()

	got, err := hetzner.ParseAlgorithm("round-robin")
	require.NoError(t, err)
	assert.Equal(t, hetzner.AlgorithmRoundRobin, got)

	got, err = hetzner.ParseAlgorithm("least-connections")
	require.NoError(t, err)
	assert.Equal(t, hetzner.AlgorithmLeastConnections, got)
}

// Only the hyphenated lower-case spellings are settings; the underscored
// ones are the Hetzner API's wire format.
func TestParseAlgorithmRejectsAnyOtherSpelling(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "least-connection", "round_robin", "least_connections", "Round-Robin", "random"} {
		_, err := hetzner.ParseAlgorithm(value)
		require.Error(t, err, value)
		assert.True(t, errors.Is(err, hetzner.ErrUnknownAlgorithm), "%v", err)
		assert.Contains(t, err.Error(), "round-robin", "the error lists the accepted values")
		assert.Contains(t, err.Error(), "least-connections", "the error lists the accepted values")
	}
}

func TestRateLimitedErrorIsMarkedAndCarriesItsPauseThroughWrapping(t *testing.T) {
	t.Parallel()

	err := errors.Wrap(hetzner.NewRateLimitedError(17*time.Second), "failed to list load balancers")

	assert.True(t, errors.Is(err, hetzner.ErrRateLimited), "%v", err)

	pause, ok := hetzner.RetryAfter(err)
	assert.True(t, ok)
	assert.Equal(t, 17*time.Second, pause)
}

func TestRetryAfterFindsNoPauseInOtherErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{nil, errors.New("connection refused"), hetzner.ErrForeignBalancer} {
		_, ok := hetzner.RetryAfter(err)
		assert.False(t, ok, "%v", err)
	}
}

// The event a foreign balancer raises names the service it belongs to.
func TestForeignBalancerErrorIsMarkedAndNamesTheBalancerAndItsOwner(t *testing.T) {
	t.Parallel()

	err := errors.Wrap(hetzner.NewForeignBalancerError("web.shop", "uid-2"), "failed to find the load balancer")

	assert.True(t, errors.Is(err, hetzner.ErrForeignBalancer), "%v", err)
	assert.Contains(t, err.Error(), "web.shop")
	assert.Contains(t, err.Error(), "uid-2")

	owner, ok := hetzner.ForeignOwner(err)
	assert.True(t, ok)
	assert.Equal(t, "uid-2", owner)
}

func TestForeignOwnerFindsNoOwnerInOtherErrors(t *testing.T) {
	t.Parallel()

	for _, err := range []error{nil, errors.New("connection refused"), hetzner.ErrUnrecognisedBalancer} {
		_, ok := hetzner.ForeignOwner(err)
		assert.False(t, ok, "%v", err)
	}
}

func TestErrorClassesNeverMatchEachOther(t *testing.T) {
	t.Parallel()

	classes := []error{
		hetzner.ErrRateLimited,
		hetzner.ErrForeignBalancer,
		hetzner.ErrUnrecognisedBalancer,
		hetzner.ErrBalancerUnrecognisableWithoutNodes,
	}

	for i, class := range classes {
		marked := errors.Mark(errors.New("cause"), class)
		for j, other := range classes {
			assert.Equal(t, i == j, errors.Is(marked, other), "%v marked as %v", other, class)
		}
	}
}

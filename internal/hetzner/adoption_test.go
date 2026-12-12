package hetzner_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/hetzner"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// labelWriteHold is how long the first label write of a balancer waits
// for a second lookup of its name before it goes through.
const labelWriteHold = 200 * time.Millisecond

// racingFake serves fake, holding the first write to the balancer with id
// until its name has been looked up twice, or labelWriteHold has passed,
// and counting the writes to it.
type racingFake struct {
	fake   *fakehcloud.Server
	path   string
	name   string
	looked atomic.Int32
	second chan struct{}
	hold   sync.Once
	writes atomic.Int32
}

func (r *racingFake) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	switch {
	case request.Method == http.MethodGet && request.URL.Path == "/load_balancers" && request.URL.Query().Get("name") == r.name:
		if r.looked.Add(1) == 2 {
			close(r.second)
		}
	case request.Method == http.MethodPut && request.URL.Path == r.path:
		r.writes.Add(1)
		r.hold.Do(func() {
			select {
			case <-r.second:
			case <-time.After(labelWriteHold):
			}
		})
	}

	r.fake.ServeHTTP(w, request)
}

type outcome struct {
	uid    string
	result hetzner.Result
	err    error
}

func TestTwoServicesReconciledAtOnceNeverBothTakeOneUnlabelledBalancer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		seed   string
		edit   func(uid string) func(*hetzner.Spec)
		legacy bool
	}{
		{
			name: "the same balancer name: the other gets the balancer of another service",
			seed: "web.shop",
			edit: func(string) func(*hetzner.Spec) { return func(s *hetzner.Spec) { s.LegacyName = "" } },
		},
		{
			name:   "the same legacy name: the other creates a balancer of its own",
			seed:   "web",
			edit:   func(uid string) func(*hetzner.Spec) { return func(s *hetzner.Spec) { s.Name = "web." + uid } },
			legacy: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fake := fakehcloud.New()
			id := fake.AddBalancer(unlabelled(tc.seed, targetsOf("198.51.100.1")...))
			racing := &racingFake{fake: fake, path: balancerPath(id), name: tc.seed, second: make(chan struct{})}
			server := httptest.NewServer(racing)
			t.Cleanup(server.Close)

			client := hetzner.New(token,
				hetzner.WithEndpoint(server.URL),
				hetzner.WithClock(fakehcloud.NewClock(start)),
				hetzner.WithLogger(slog.New(slog.DiscardHandler)),
				hetzner.WithInstantPolls(),
			)

			outcomes := make([]outcome, 2)

			var wg sync.WaitGroup

			for i, uid := range []string{"uid-a", "uid-b"} {
				wg.Go(func() {
					result, err := client.Reconcile(t.Context(), newSpec(uid, tc.edit(uid)))
					outcomes[i] = outcome{uid: uid, result: result, err: err}
				})
			}

			wg.Wait()

			var winners, losers []outcome

			for _, o := range outcomes {
				if o.err == nil && o.result.Balancer.ID == id {
					winners = append(winners, o)
				} else {
					losers = append(losers, o)
				}
			}

			require.Len(t, winners, 1, "exactly one service takes the balancer")
			require.Len(t, losers, 1)

			balancer, ok := fake.Balancer(id)
			require.True(t, ok)
			assert.Equal(t, winners[0].uid, balancer.Labels[hetzner.OwnerLabel])
			assert.Equal(t, int32(1), racing.writes.Load(), "only the winner writes to the balancer's labels")

			if tc.legacy {
				require.NoError(t, losers[0].err)
				assert.NotEqual(t, id, losers[0].result.Balancer.ID)

				return
			}

			requireClass(t, losers[0].err, hetzner.ErrForeignBalancer)

			owner, isForeign := hetzner.ForeignOwner(losers[0].err)
			assert.True(t, isForeign)
			assert.Equal(t, winners[0].uid, owner)
		})
	}
}

func TestServiceWaitingForAnotherServicesLookupGivesUpWithItsContext(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	held := make(chan struct{})
	release := make(chan struct{})

	var balancerLookups atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		selector := request.URL.Query().Get("label_selector")

		switch {
		case request.URL.Path == "/load_balancers" && selector == hetzner.OwnerLabel+"=uid-a":
			close(held)
			<-release
		case request.URL.Path == "/load_balancers" && selector == hetzner.OwnerLabel+"=uid-b":
			balancerLookups.Add(1)
		}

		fake.ServeHTTP(w, request)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	// The held lookup must outlast the test, so that only the waiting
	// service's own context can end its wait.
	client := hetzner.New(token,
		hetzner.WithEndpoint(server.URL),
		hetzner.WithClock(fakehcloud.NewClock(start)),
		hetzner.WithLogger(slog.New(slog.DiscardHandler)),
		hetzner.WithInstantPolls(),
		hetzner.WithRequestTimeout(time.Hour),
	)

	go func() { _, _ = client.Reconcile(t.Context(), newSpec("uid-a")) }()

	<-held

	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := client.Reconcile(ctx, newSpec("uid-b"))
		done <- err
	}()

	var err error

	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the waiting service did not give up when its context ended")
	}

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, "failed to wait for another service's balancer lookup")
	assert.Zero(t, balancerLookups.Load(), "the waiting service never looks its balancer up")
}

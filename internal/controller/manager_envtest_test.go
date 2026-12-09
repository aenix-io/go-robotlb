//go:build envtest

package controller_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/controller"
)

func TestManagerAnswersHealthAndReadinessProbes(t *testing.T) {
	t.Parallel()

	env := &envtest.Environment{}
	restConfig, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })

	probeAddress := freeAddress(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- controller.Run(ctx, restConfig, &config.Config{
			MetricsBindAddress:      "0",
			HealthProbeBindAddress:  probeAddress,
			MaxConcurrentReconciles: 1,
		})
	}()

	for _, path := range []string{"/healthz", "/readyz"} {
		assert.Eventually(t, func() bool {
			return probeStatus(t, "http://"+probeAddress+path) == http.StatusOK
		}, 30*time.Second, 100*time.Millisecond, "%s never answered 200", path)
	}

	cancel()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not stop within 30s of its context ending")
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	address := listener.Addr().String()
	require.NoError(t, listener.Close())

	return address
}

func probeStatus(t *testing.T, url string) int {
	t.Helper()

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	require.NoError(t, err)

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}

	_ = response.Body.Close()

	return response.StatusCode
}

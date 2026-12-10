package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func get(t *testing.T, url string) int {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	require.NoError(t, err)

	client := &http.Client{Timeout: 5 * time.Second}

	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	return resp.StatusCode
}

func TestRunServesTheAPIAndTheControlEndpointsUntilTheContextEnds(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- run(ctx, listener) }()

	base := "http://" + listener.Addr().String()
	assert.Equal(t, http.StatusOK, get(t, base+"/_fake/health"))
	assert.Equal(t, http.StatusOK, get(t, base+"/load_balancer_types"))

	cancel()
	require.NoError(t, <-done)
}

func TestRunFailsWhenItCannotServe(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, listener.Close())

	require.Error(t, run(t.Context(), listener))
}

func TestServeExitsWithOneWhenItCannotListen(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 1, serve("127.0.0.1:-1"))
}

// Not parallel: the signal goes to the whole test process.
func TestServeStopsCleanlyOnSIGTERM(t *testing.T) {
	probe, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)

	address := probe.Addr().String()
	require.NoError(t, probe.Close())

	exited := make(chan int, 1)

	go func() { exited <- serve(address) }()

	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/_fake/health", nil)
		if err != nil {
			return false
		}

		resp, err := (&http.Client{Timeout: time.Second}).Do(req)
		if err != nil {
			return false
		}

		_ = resp.Body.Close()

		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 50*time.Millisecond, "the fake answers")

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
	assert.Equal(t, 0, <-exited)
}

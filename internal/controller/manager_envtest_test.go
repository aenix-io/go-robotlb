//go:build envtest

package controller_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

// Run registers its controller name in process-global state, so each
// invocation runs in a fresh process.
func TestRunAnswersProbesAndNamesItsBuildVersionToHetzner(t *testing.T) {
	t.Parallel()

	if os.Getenv(runTestHelperEnv) != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), runTestHelperEnv+"=1")
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, string(output))

		return
	}

	env := &envtest.Environment{}
	restConfig, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, env.Stop()) })

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	probeAddress := freeAddress(t)
	cfg := testConfig(t, "--metrics-bind-address=0", "--health-probe-bind-address="+probeAddress, "--hcloud-endpoint="+server.URL)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- controller.Run(ctx, restConfig, cfg, "v9.8.7-test") }()

	for _, path := range []string{"/healthz", "/readyz"} {
		assert.Eventually(t, func() bool {
			return probeStatus(t, "http://"+probeAddress+path) == http.StatusOK
		}, 30*time.Second, 100*time.Millisecond, "%s never answered 200", path)
	}

	c, err := client.New(restConfig, client.Options{})
	require.NoError(t, err)

	svc := lbService("web", func(svc *corev1.Service) {
		svc.Namespace = "default"
		svc.UID = ""
		svc.ResourceVersion = ""
		svc.Spec.Ports[0].NodePort = 0
	})
	require.NoError(t, c.Create(t.Context(), svc))
	require.Eventually(t, func() bool { return len(fake.Journal()) > 0 }, 30*time.Second, 100*time.Millisecond, "the controller never called Hetzner")
	assert.Contains(t, fake.Journal()[0].UserAgent, "go-robotlb/v9.8.7-test")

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

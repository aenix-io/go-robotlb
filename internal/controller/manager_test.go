package controller_test

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

func TestHetznerRequestsGoToTheConfiguredEndpoint(t *testing.T) {
	t.Parallel()

	fake := fakehcloud.New()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	balancers := controller.NewBalancers(testConfig(t, "--hcloud-endpoint="+server.URL))
	_, err := balancers.MaxTargets(t.Context(), "lb11")
	require.NoError(t, err)
	assert.NotEmpty(t, fake.Journal())
}

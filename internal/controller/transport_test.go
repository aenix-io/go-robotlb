package controller_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

// noCloseIdleConnections keeps httptest.Server.Close from closing idle connections shared by parallel tests.
type noCloseIdleConnections struct{ http.RoundTripper }

func init() {
	http.DefaultTransport = noCloseIdleConnections{RoundTripper: http.DefaultTransport.(*http.Transport).Clone()}
}

func TestDefaultTransportDoesNotCloseSharedIdleConnections(t *testing.T) {
	t.Parallel()

	_, ok := http.DefaultTransport.(interface{ CloseIdleConnections() })
	assert.False(t, ok)
}

package fakehcloud_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/cockroachdb/errors"
)

var errSharedTransport = errors.New("request used the shared default HTTP transport")

type refuseSharedTransport struct{}

func (refuseSharedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errSharedTransport
}

// httptest.Server.Close closes idle connections on http.DefaultTransport,
// which can fail a parallel test about to reuse one. Requests here use
// their server's own client instead.
func TestMain(m *testing.M) {
	http.DefaultTransport = refuseSharedTransport{}
	os.Exit(m.Run())
}

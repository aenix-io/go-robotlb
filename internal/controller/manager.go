// Package controller runs the controller-runtime manager and the Service
// reconciler.
package controller

import (
	"context"

	"github.com/cockroachdb/errors"
	"k8s.io/client-go/rest"

	"github.com/aenix-io/go-robotlb/internal/config"
)

// LeaderElectionID is the name of the Lease replicas compete for.
const LeaderElectionID = "robotlb-leader"

// ErrNotImplemented is returned by Run until the manager is wired.
var ErrNotImplemented = errors.New("not implemented")

// Run starts the manager with the Service reconciler, its health and
// readiness probes, and leader election when cfg asks for it, and blocks
// until ctx is done.
func Run(ctx context.Context, restConfig *rest.Config, cfg *config.Config) error {
	return ErrNotImplemented
}

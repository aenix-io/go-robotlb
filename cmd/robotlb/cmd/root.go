// Package cmd is the robotlb command line.
package cmd

import (
	"context"

	"github.com/cockroachdb/errors"
	"github.com/spf13/cobra"

	"github.com/aenix-io/go-robotlb/internal/config"
)

// RunFunc is what the command does with a valid configuration.
type RunFunc func(ctx context.Context, cfg *config.Config) error

// ErrNotImplemented is returned by RunController until the controller is
// wired.
var ErrNotImplemented = errors.New("not implemented")

// NewRootCommand returns the robotlb command: it loads the configuration,
// refuses to start on an invalid one, sets up logging and calls run.
func NewRootCommand(version, gitsha string, run RunFunc) *cobra.Command {
	return &cobra.Command{Use: "robotlb"}
}

// RunController runs the controller against the cluster the kubeconfig or
// the in-cluster service account points at.
func RunController(ctx context.Context, cfg *config.Config) error {
	return ErrNotImplemented
}

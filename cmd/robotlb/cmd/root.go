// Package cmd is the robotlb command line.
package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cockroachdb/errors"
	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/aenix-io/go-robotlb/internal/config"
	"github.com/aenix-io/go-robotlb/internal/controller"
	"github.com/aenix-io/go-robotlb/internal/logging"
)

// RunFunc is what the command does with a valid configuration.
type RunFunc func(ctx context.Context, cfg *config.Config) error

// NewRootCommand returns the robotlb command: it loads the configuration,
// refuses to start on an invalid one, sets up logging and calls run.
func NewRootCommand(version, gitsha string, run RunFunc) *cobra.Command {
	root := &cobra.Command{
		Use:           "robotlb",
		Short:         "Hetzner Cloud load balancers for LoadBalancer services on Hetzner Robot nodes",
		Version:       version,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	settings, bindErr := config.Bind(root.Flags())

	root.RunE = func(cmd *cobra.Command, _ []string) error {
		if bindErr != nil {
			return errors.Wrap(bindErr, "failed to define the flags")
		}

		cfg, err := config.Load(settings)
		if err != nil {
			return errors.Wrap(err, "refusing to start")
		}

		logger := logging.New(cmd.OutOrStdout(), cfg.LogLevel, cfg.LogFormat, string(cfg.HCloudToken))
		slog.SetDefault(logger)
		ctrl.SetLogger(logr.FromSlogHandler(logger.Handler()))

		// klog hands its warning and fatal lines to its logger as info.
		klogLevel := cfg.LogLevel
		if klogLevel < logging.LevelOff {
			klogLevel = min(klogLevel, slog.LevelInfo)
		}

		klog.SetLogger(logr.FromSlogHandler(logging.New(cmd.OutOrStdout(), klogLevel, cfg.LogFormat, string(cfg.HCloudToken)).Handler()))
		logger.Info("starting robotlb", "version", version, "gitsha", gitsha, "config", cfg)

		ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()

		return run(ctx, cfg)
	}

	return root
}

// RunController runs the controller of the given build version against the
// cluster the kubeconfig or the in-cluster service account points at.
func RunController(version string) RunFunc {
	return func(ctx context.Context, cfg *config.Config) error {
		restConfig, err := ctrl.GetConfig()
		if err != nil {
			return errors.Wrap(err, "failed to load the kubeconfig")
		}

		return errors.Wrap(controller.Run(ctx, restConfig, cfg, version), "failed to run the controller")
	}
}

// FormatError renders err for the terminal: a rejected configuration as
// the list of what is wrong, anything else with its stack traces.
func FormatError(err error) string {
	if errors.Is(err, config.ErrInvalid) {
		return err.Error()
	}

	return fmt.Sprintf("%+v", err)
}

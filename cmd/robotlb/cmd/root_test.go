package cmd_test

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/aenix-io/go-robotlb/cmd/robotlb/cmd"
	"github.com/aenix-io/go-robotlb/internal/config"
)

const token = "hcloud0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUV"

// execute runs the robotlb command with args and returns the configuration
// it ran with, nil if it never ran, and everything it printed.
func execute(t *testing.T, args ...string) (*config.Config, string, error) {
	t.Helper()

	var (
		ran *config.Config
		out bytes.Buffer
	)

	root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(_ context.Context, cfg *config.Config) error {
		ran = cfg

		return nil
	})
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&out)

	err := root.ExecuteContext(t.Context())

	return ran, out.String(), err
}

func TestRootCommandRunsWithTheConfigurationFromTheEnvironment(t *testing.T) {
	t.Setenv("ROBOTLB_HCLOUD_TOKEN", token)
	t.Setenv("ROBOTLB_DEFAULT_LB_TYPE", "lb21")

	cfg, _, err := execute(t)
	require.NoError(t, err)
	require.NotNil(t, cfg, "the command never ran")
	assert.Equal(t, config.Secret(token), cfg.HCloudToken)
	assert.Equal(t, "lb21", cfg.DefaultLBType)
}

func TestRootCommandRefusesToStartWithAnInvalidConfiguration(t *testing.T) {
	t.Parallel()

	cfg, _, err := execute(t, "--hcloud-token="+token, "--resync-interval=0")
	require.Error(t, err)
	assert.True(t, errors.Is(err, config.ErrInvalid), "%v", err)
	assert.Contains(t, err.Error(), "ROBOTLB_RESYNC_INTERVAL")
	assert.Nil(t, cfg, "the command ran with an invalid configuration")
}

func TestStartupLogNamesTheVersionAndHidesTheHCloudToken(t *testing.T) {
	t.Parallel()

	_, out, err := execute(t, "--hcloud-token="+token, "--default-lb-type=lb21")
	require.NoError(t, err)
	assert.Contains(t, out, "v0.0.0-test")
	assert.Contains(t, out, "0123abc")
	assert.Contains(t, out, "lb21", "the startup log carries the configuration")
	assert.NotContains(t, out, token)
}

// It sets the environment, so it runs alone: no other test replaces the
// process's loggers while it writes through them.
func TestKlogAndStandardLogLinesHaveTheTokenRedacted(t *testing.T) {
	t.Setenv("ROBOTLB_HCLOUD_TOKEN", token)

	var out bytes.Buffer

	root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(context.Context, *config.Config) error {
		klog.InfoS("klog line "+token, "value", "klog value "+token)
		log.Print("stdlib line " + token)

		return nil
	})
	root.SetArgs(nil)
	root.SetOut(&out)
	root.SetErr(&out)
	require.NoError(t, root.ExecuteContext(t.Context()))

	assert.Contains(t, out.String(), `"msg":"klog line [redacted]"`, "klog writes in the configured format")
	assert.Contains(t, out.String(), "klog value [redacted]")
	assert.Contains(t, out.String(), "stdlib line [redacted]")
	assert.NotContains(t, out.String(), token)
}

// logOf runs the command with the configuration from the environment and
// a run function that calls write, and returns what the command printed.
func logOf(t *testing.T, write func()) string {
	t.Helper()

	var out bytes.Buffer

	root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(context.Context, *config.Config) error {
		write()

		return nil
	})
	root.SetArgs([]string{})
	root.SetOut(&out)
	root.SetErr(&out)
	require.NoError(t, root.ExecuteContext(t.Context()))

	return out.String()
}

func TestKlogInfoAndWarningLinesAreWrittenAtLevelsWarnAndError(t *testing.T) {
	t.Setenv("ROBOTLB_HCLOUD_TOKEN", token)
	t.Setenv("ROBOTLB_LOG_FORMAT", "text")

	for _, level := range []string{"warn", "error"} {
		t.Run(level, func(t *testing.T) {
			t.Setenv("ROBOTLB_LOG_LEVEL", level)

			out := logOf(t, func() {
				klog.InfoS("klog info line")
				klog.Warning("klog warning line")
			})
			assert.Contains(t, out, `msg="klog info line"`, "klog writes in the configured format")
			assert.Contains(t, out, "klog warning line")
			assert.NotContains(t, out, "v0.0.0-test", "the controller's own info lines, such as the startup line, follow the level")
		})
	}
}

// A logger the command failed to set would write to the process's
// standard error, so the command runs in a process of its own, the test
// binary again, and the test reads everything that process writes.
func TestNothingIsWrittenAtLevelOff(t *testing.T) {
	t.Parallel()

	if os.Getenv("ROBOTLB_TEST_LOG_OFF") == "1" {
		// The error proves the run function was reached and wrote its lines.
		errWrote := errors.New("wrote")

		root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(context.Context, *config.Config) error {
			klog.InfoS("klog info line")
			klog.ErrorS(nil, "klog error line")
			log.Print("stdlib line")

			return errWrote
		})
		root.SetArgs([]string{"--hcloud-token=" + token, "--log-level=off"})

		if !errors.Is(root.Execute(), errWrote) {
			os.Exit(1)
		}

		os.Exit(0)
	}

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "ROBOTLB_TEST_LOG_OFF=1")

	out, err := child.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Empty(t, string(out))
}

// klog exits after a fatal line, so the command runs in a process of its
// own: the test binary again, told by the environment to run the command.
func TestKlogFatalLineIsWrittenAtLevelWarnBeforeTheExit(t *testing.T) {
	t.Parallel()

	if os.Getenv("ROBOTLB_TEST_KLOG_FATAL") == "1" {
		root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(context.Context, *config.Config) error {
			klog.Fatal("klog fatal line " + token)

			return nil
		})
		root.SetArgs([]string{"--hcloud-token=" + token, "--log-level=warn"})

		_ = root.Execute()

		os.Exit(0)
	}

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "ROBOTLB_TEST_KLOG_FATAL=1")

	out, err := child.CombinedOutput()

	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "%s", out)
	assert.Equal(t, 255, exit.ExitCode())
	assert.Contains(t, string(out), "klog fatal line [redacted]")
}

// controller-runtime keeps the first logger a process gives it, so the
// command runs in a process of its own: the test binary again, told by
// the environment to run the command instead of the test.
func TestControllerRuntimeLinesHaveTheTokenRedacted(t *testing.T) {
	t.Parallel()

	if os.Getenv("ROBOTLB_TEST_CONTROLLER_RUNTIME_LOG") == "1" {
		root := cmd.NewRootCommand("v0.0.0-test", "0123abc", func(context.Context, *config.Config) error {
			ctrl.Log.Info("controller-runtime line " + token)

			return nil
		})
		root.SetArgs([]string{"--hcloud-token=" + token})

		if root.Execute() != nil {
			os.Exit(1)
		}

		os.Exit(0)
	}

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestControllerRuntimeLinesHaveTheTokenRedacted$")
	child.Env = append(os.Environ(), "ROBOTLB_TEST_CONTROLLER_RUNTIME_LOG=1")

	out, err := child.CombinedOutput()
	require.NoError(t, err, "%s", out)
	assert.Contains(t, string(out), "controller-runtime line [redacted]")
	assert.NotContains(t, string(out), token)
}

// The test binary runs the other tests again with an argument of its own,
// which a command that read the process's arguments would refuse.
func TestCommandTestsIgnoreTheArgumentsOfTheTestBinary(t *testing.T) {
	t.Parallel()

	child := exec.CommandContext(t.Context(), os.Args[0], "-test.skip=^"+t.Name()+"$", "extra")

	out, err := child.CombinedOutput()
	require.NoError(t, err, "%s", out)
}

func TestVersionFlagPrintsTheVersionWithoutStarting(t *testing.T) {
	t.Parallel()

	cfg, out, err := execute(t, "--version")
	require.NoError(t, err)
	assert.Contains(t, out, "v0.0.0-test")
	assert.Nil(t, cfg)
}

func TestRootCommandRefusesPositionalArguments(t *testing.T) {
	t.Parallel()

	cfg, _, err := execute(t, "--hcloud-token="+token, "lb21")
	require.ErrorContains(t, err, "lb21")
	assert.Nil(t, cfg, "the command ran with a positional argument")
}

func TestARejectedConfigurationIsReportedWithoutStackTraces(t *testing.T) {
	t.Parallel()

	_, _, err := execute(t, "--resync-interval=0", "--default-ip-mode=vip")
	require.Error(t, err)

	report := cmd.FormatError(err)
	assert.Contains(t, report, "ROBOTLB_RESYNC_INTERVAL")
	assert.Contains(t, report, "ROBOTLB_DEFAULT_IP_MODE")
	assert.NotContains(t, report, "stack trace")
}

func TestAnyOtherErrorIsReportedWithItsStackTrace(t *testing.T) {
	t.Parallel()

	report := cmd.FormatError(errors.Wrap(errors.New("connection refused"), "failed to start the manager"))
	assert.Contains(t, report, "failed to start the manager: connection refused")
	assert.Contains(t, report, "stack trace")
}

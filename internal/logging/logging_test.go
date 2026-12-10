package logging_test

import (
	"bytes"
	json "encoding/json/v2"
	"log/slog"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/aenix-io/go-robotlb/internal/logging"
)

// The default is INFO, upper case, so a level name matches in any case.
func TestParseLevelAcceptsLevelNamesInAnyCaseAndTheirNumbers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		value string
		want  slog.Level
	}{
		{"INFO", slog.LevelInfo},
		{"info", slog.LevelInfo},
		{"Info", slog.LevelInfo},
		{"ERROR", slog.LevelError},
		{"error", slog.LevelError},
		{"WARN", slog.LevelWarn},
		{"warn", slog.LevelWarn},
		{"DEBUG", slog.LevelDebug},
		{"debug", slog.LevelDebug},
		{"TRACE", logging.LevelTrace},
		{"trace", logging.LevelTrace},
		{"OFF", logging.LevelOff},
		{"off", logging.LevelOff},
		{"0", logging.LevelOff},
		{"1", slog.LevelError},
		{"2", slog.LevelWarn},
		{"3", slog.LevelInfo},
		{"4", slog.LevelDebug},
		{"5", logging.LevelTrace},
	}

	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()

			got, err := logging.ParseLevel(tt.value)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseLevelRejectsAnyOtherValue(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"warning", "verbose", "info ", "6", "-1"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()

			_, err := logging.ParseLevel(value)
			require.Error(t, err)
			assert.True(t, errors.Is(err, logging.ErrUnknownLevel), "%v", err)
			assert.Contains(t, err.Error(), "debug", "the error lists the accepted levels")
		})
	}
}

func TestEmptyLogLevelIsInfo(t *testing.T) {
	t.Parallel()

	got, err := logging.ParseLevel("")
	require.NoError(t, err)
	assert.Equal(t, slog.LevelInfo, got)
}

func TestParseFormatAcceptsJSONAndText(t *testing.T) {
	t.Parallel()

	for _, format := range []logging.Format{logging.FormatJSON, logging.FormatText} {
		got, err := logging.ParseFormat(string(format))
		require.NoError(t, err)
		assert.Equal(t, format, got)
	}
}

func TestParseFormatRejectsAnyOtherValue(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "JSON", "yaml", "logfmt"} {
		_, err := logging.ParseFormat(value)
		require.Error(t, err, value)
		assert.True(t, errors.Is(err, logging.ErrUnknownFormat), "%v", err)
	}
}

func TestNewWritesJSONRecordsAtAndAboveTheLevel(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logger := logging.New(&out, slog.LevelInfo, logging.FormatJSON)
	logger.Debug("hidden")
	logger.Info("shown", "key", "value")

	var record map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &record), out.String())
	assert.Equal(t, "shown", record["msg"])
	assert.Equal(t, "value", record["key"])
	assert.NotContains(t, out.String(), "hidden")
}

func TestNewWritesTextRecords(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logging.New(&out, slog.LevelInfo, logging.FormatText).Info("shown", "key", "value")

	assert.Contains(t, out.String(), "level=INFO")
	assert.Contains(t, out.String(), "key=value")
}

// controller-runtime logs through logr at V(1) and up, which slog sees as
// levels -1 and below, between DEBUG and INFO for V(1) to V(3); a filter on
// level DEBUG must still match all of them.
func TestNewRendersEveryLevelBelowInfoAsDebug(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logger := logging.New(&out, logging.LevelTrace, logging.FormatText)
	logr.FromSlogHandler(logger.Handler()).V(1).Info("just below info")
	logger.Log(t.Context(), slog.LevelDebug-3, "below debug")

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 2, out.String())

	for _, line := range lines {
		assert.Contains(t, line, "level=DEBUG ")
	}
}

func TestOffLevelWritesNothing(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logging.New(&out, logging.LevelOff, logging.FormatJSON).Error("failure")

	assert.Empty(t, out.String())
}

// controller-runtime logs through logr, whose Error skips the level check
// that slog.Logger makes before calling the handler.
func TestOffLevelWritesNothingThroughLogrErrors(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logger := logr.FromSlogHandler(logging.New(&out, logging.LevelOff, logging.FormatJSON).Handler())
	logger.Error(errors.New("unable to load in-cluster config"), "failure")
	logger.WithValues("controller", "service").Error(errors.New("conflict"), "failure")

	assert.Empty(t, out.String())
}

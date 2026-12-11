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

	logger := logging.New(&out, slog.LevelInfo, logging.FormatJSON, "")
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

	logging.New(&out, slog.LevelInfo, logging.FormatText, "").Info("shown", "key", "value")

	assert.Contains(t, out.String(), "level=INFO")
	assert.Contains(t, out.String(), "key=value")
}

// controller-runtime logs through logr at V(1) and up, which slog sees as
// levels -1 and below, between DEBUG and INFO for V(1) to V(3); a filter on
// level DEBUG must still match all of them.
func TestNewRendersEveryLevelBelowInfoAsDebug(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logger := logging.New(&out, logging.LevelTrace, logging.FormatText, "")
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

	logging.New(&out, logging.LevelOff, logging.FormatJSON, "").Error("failure")

	assert.Empty(t, out.String())
}

// controller-runtime logs through logr, whose Error skips the level check
// that slog.Logger makes before calling the handler.
func TestOffLevelWritesNothingThroughLogrErrors(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	logger := logr.FromSlogHandler(logging.New(&out, logging.LevelOff, logging.FormatJSON, "").Handler())
	logger.Error(errors.New("unable to load in-cluster config"), "failure")
	logger.WithValues("controller", "service").Error(errors.New("conflict"), "failure")

	assert.Empty(t, out.String())
}

// valuer, named, stringer, marshaler and hiding reach a handler as a
// LogValuer and as values of kind Any that are no error, each of which a
// handler may write in a form of its own.
type (
	valuer    string
	named     string
	stringer  string
	marshaler string
	hiding    struct {
		Name string `json:"name"`
	}
)

func (v valuer) LogValue() slog.Value { return slog.StringValue(string(v)) }

func (s stringer) String() string { return string(s) }

func (m marshaler) MarshalText() ([]byte, error) { return []byte(m), nil }

// String hides the field that the JSON handler still writes.
func (hiding) String() string { return "hidden" }

// logEveryPath writes two records that carry token in every place a handler
// writes text from: the message, a string attribute, an error attribute, a
// value inside a group, an attribute bound with With, and, under a group
// opened with WithGroup, a LogValuer and values of kind Any.
func logEveryPath(logger *slog.Logger, token string) {
	logger.With("bound", "with "+token).Error("message "+token,
		"plain", "attr "+token,
		"error", errors.New("failed: "+token),
		slog.Group("inner", "value", "grouped "+token))
	logger.WithGroup("g").Error("group message "+token,
		"valuer", valuer("resolved "+token),
		"names", []string{"name " + token},
		"named", named("named "+token),
		"stringer", stringer("stringer "+token),
		"marshaler", marshaler("marshaled "+token),
		"hiding", hiding{Name: "field " + token},
		"bytes", []byte("bytes "+token))
}

func TestEveryLogRecordHasTheTokenRedacted(t *testing.T) {
	t.Parallel()

	const token = "0123456789abcdefghijklmnopqrstuv"

	var out bytes.Buffer

	logEveryPath(logging.New(&out, slog.LevelInfo, logging.FormatJSON, token), token)

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, lines, 2, out.String())

	var first struct {
		Msg   string `json:"msg"`
		Bound string `json:"bound"`
		Plain string `json:"plain"`
		Error string `json:"error"`
		Inner struct {
			Value string `json:"value"`
		} `json:"inner"`
	}
	require.NoError(t, json.Unmarshal([]byte(lines[0]), &first), lines[0])
	assert.Equal(t, "message [redacted]", first.Msg)
	assert.Equal(t, "with [redacted]", first.Bound)
	assert.Equal(t, "attr [redacted]", first.Plain)
	assert.Equal(t, "failed: [redacted]", first.Error)
	assert.Equal(t, "grouped [redacted]", first.Inner.Value)

	var second struct {
		Msg string `json:"msg"`
		G   struct {
			Valuer    string   `json:"valuer"`
			Names     []string `json:"names"`
			Named     string   `json:"named"`
			Stringer  string   `json:"stringer"`
			Marshaler string   `json:"marshaler"`
			Hiding    struct {
				Name string `json:"name"`
			} `json:"hiding"`
		} `json:"g"`
	}
	require.NoError(t, json.Unmarshal([]byte(lines[1]), &second), lines[1])
	assert.Equal(t, "group message [redacted]", second.Msg)
	assert.Equal(t, "resolved [redacted]", second.G.Valuer)
	assert.Equal(t, []string{"name [redacted]"}, second.G.Names)
	assert.Equal(t, "named [redacted]", second.G.Named)
	assert.Equal(t, "stringer [redacted]", second.G.Stringer)
	assert.Equal(t, "marshaled [redacted]", second.G.Marshaler)
	assert.Equal(t, "field [redacted]", second.G.Hiding.Name)
	assert.NotContains(t, lines[1], token)

	// The text handler writes an error with its stack: the token stays out
	// of that, and the stack stays in.
	out.Reset()
	logEveryPath(logging.New(&out, slog.LevelInfo, logging.FormatText, token), token)
	assert.NotContains(t, out.String(), token)
	assert.Contains(t, out.String(), "failed: [redacted]")
	assert.Contains(t, out.String(), "logging_test.go", "the stack of the error is gone")
	assert.Contains(t, out.String(), `bytes="bytes [redacted]"`)
}

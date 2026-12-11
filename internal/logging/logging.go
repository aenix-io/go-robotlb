// Package logging builds the controller's slog logger.
package logging

import (
	"io"
	"log/slog"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
)

// Format is the encoding of log records.
type Format string

const (
	// FormatJSON writes one JSON object per record.
	FormatJSON Format = "json"
	// FormatText writes key=value pairs.
	FormatText Format = "text"
)

// LevelOff is above every level slog or logr emits, so a logger at it
// writes nothing.
const LevelOff = slog.Level(1 << 30)

// LevelTrace lets through every verbosity controller-runtime logs at.
const LevelTrace = slog.LevelDebug - 4

// ErrUnknownLevel is returned by ParseLevel for a value it does not accept.
var ErrUnknownLevel = errors.New("unknown log level")

// ErrUnknownFormat is returned by ParseFormat for a value other than json or text.
var ErrUnknownFormat = errors.New("unknown log format")

// levels is indexed by the number a level may also be given as.
//
//nolint:gochecknoglobals // a lookup table; a function returning it would rebuild it per call for nothing
var levels = [...]struct {
	name  string
	level slog.Level
}{
	{"off", LevelOff},
	{"error", slog.LevelError},
	{"warn", slog.LevelWarn},
	{"info", slog.LevelInfo},
	{"debug", slog.LevelDebug},
	{"trace", LevelTrace},
}

// ParseLevel maps a log level setting to its slog level: off, error, warn,
// info, debug or trace in any case, or the numbers 0 to 5 in that order.
// Empty is info.
func ParseLevel(value string) (slog.Level, error) {
	if value == "" {
		return slog.LevelInfo, nil
	}

	number, err := strconv.Atoi(value)
	if err == nil && number >= 0 && number < len(levels) {
		return levels[number].level, nil
	}

	for _, known := range levels {
		if strings.EqualFold(value, known.name) {
			return known.level, nil
		}
	}

	return slog.LevelInfo, errors.Wrapf(ErrUnknownLevel,
		"%q, want off, error, warn, info, debug or trace, in any case, or 0 to 5", value)
}

// ParseFormat maps a log format setting to its Format.
func ParseFormat(value string) (Format, error) {
	switch format := Format(value); format {
	case FormatJSON, FormatText:
		return format, nil
	}

	return "", errors.Wrapf(ErrUnknownFormat, "%q, want json or text", value)
}

// New returns a logger that writes records at level and above to out,
// with token redacted from every line it writes.
// Every record below info renders as DEBUG, so a filter on DEBUG also
// matches controller-runtime's verbose records, which slog would render
// as DEBUG+3 and the like.
func New(out io.Writer, level slog.Level, format Format, token string) *slog.Logger {
	// logr's Error reaches the handler without a level check, so only a
	// handler that drops everything keeps LevelOff silent through logr.
	if level >= LevelOff {
		return slog.New(slog.DiscardHandler)
	}

	if token != "" {
		out = redactingWriter{out: out, token: token}
	}

	opts := &slog.HandlerOptions{Level: level, ReplaceAttr: debugBelowInfo}

	if format == FormatText {
		return slog.New(slog.NewTextHandler(out, opts))
	}

	return slog.New(slog.NewJSONHandler(out, opts))
}

func debugBelowInfo(groups []string, attr slog.Attr) slog.Attr {
	if len(groups) > 0 || attr.Key != slog.LevelKey {
		return attr
	}

	if level, ok := attr.Value.Any().(slog.Level); ok && level < slog.LevelInfo {
		attr.Value = slog.StringValue(slog.LevelDebug.String())
	}

	return attr
}

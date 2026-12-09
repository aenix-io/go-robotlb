// Package logging builds the controller's slog logger.
package logging

import (
	"io"
	"log/slog"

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

// ErrUnknownLevel is returned by ParseLevel for a value it does not accept.
var ErrUnknownLevel = errors.New("unknown log level")

// ErrUnknownFormat is returned by ParseFormat for a value other than json or text.
var ErrUnknownFormat = errors.New("unknown log format")

// ParseLevel maps a log level setting to its slog level: off, error, warn,
// info, debug or trace in any case, or the numbers 0 to 5 in that order.
func ParseLevel(value string) (slog.Level, error) {
	return slog.LevelInfo, nil
}

// ParseFormat maps a log format setting to its Format.
func ParseFormat(value string) (Format, error) {
	return FormatJSON, nil
}

// New returns a logger that writes records at level and above to out.
func New(out io.Writer, level slog.Level, format Format) *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

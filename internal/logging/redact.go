package logging

import (
	"io"
	"strings"
)

// Redact replaces token in text with [redacted] wherever it occurs, inside
// a longer word too. An empty token changes nothing.
func Redact(token, text string) string {
	if token == "" {
		return text
	}

	return strings.ReplaceAll(text, token, "[redacted]")
}

// redactingWriter writes every line with the token redacted. A slog
// handler writes each record in one Write, so the redaction sees the
// record exactly as it is written, in whatever form the handler encoded
// its values.
type redactingWriter struct {
	out   io.Writer
	token string
}

func (w redactingWriter) Write(line []byte) (int, error) {
	_, err := io.WriteString(w.out, Redact(w.token, string(line)))
	if err != nil {
		return 0, err //nolint:wrapcheck // a writer passes its successor's error on as the io.Writer contract expects
	}

	return len(line), nil
}

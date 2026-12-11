package logging

import (
	"io"
	"strings"
)

// wholeToken is the length from which Redact replaces the token even
// inside a longer word, where escaping such as %20 or \n can put it.
const wholeToken = 16

// Redact replaces token in text with [redacted]: a token of wholeToken
// characters or more wherever it occurs, a shorter one only where no ASCII
// letter or digit stands right before or after it, so that it never
// changes another word. An empty token changes nothing.
func Redact(token, text string) string {
	switch {
	case token == "":
		return text
	case len(token) >= wholeToken:
		return strings.ReplaceAll(text, token, "[redacted]")
	}

	var redacted strings.Builder

	for start := 0; ; {
		found := strings.Index(text[start:], token)
		if found < 0 {
			redacted.WriteString(text[start:])

			return redacted.String()
		}

		at, end := start+found, start+found+len(token)
		redacted.WriteString(text[start:at])

		if at > 0 && isAlphanumeric(text[at-1]) || end < len(text) && isAlphanumeric(text[end]) {
			redacted.WriteString(token)
		} else {
			redacted.WriteString("[redacted]")
		}

		start = end
	}
}

func isAlphanumeric(b byte) bool {
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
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

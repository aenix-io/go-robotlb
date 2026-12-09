package naming

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHashIsFNV1a64InSixteenLowercaseHexDigits(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"":       "cbf29ce484222325",
		"a":      "af63dc4c8601ec8c",
		"foobar": "85944171f73967e8",
	} {
		assert.Equal(t, want, hash(input), "%q", input)
	}
}

package mcpclient

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Scenario: what a server's error may repeat of the headers it was sent is hidden, whole and in its parts, and any
// Bearer or Basic credential; short words stay; a long text is cut after it was hidden.
func TestAnErrorHidesTheHeadersItWasSent(t *testing.T) {
	t.Parallel()

	r := newRedactor(map[string]string{
		"Authorization": "Bearer sk-abcdef0123456789",
		"Cookie":        "session=cookie-value-0123; theme=dark",
		"X-Short":       "abc",
	})

	assert.Equal(t, "bad [REDACTED] and [REDACTED] and [REDACTED], abc dark",
		r.text("bad Bearer sk-abcdef0123456789 and sk-abcdef0123456789 and cookie-value-0123, abc dark"))
	assert.Equal(t, "header Basic [REDACTED] refused", r.text("header Basic dXNlcjpwYXNz refused"))

	long := r.text(strings.Repeat("x", 600) + "sk-abcdef0123456789")
	assert.LessOrEqual(t, len(long), maxReasonBytes+len("... (cut)"))
	assert.NotContains(t, long, "sk-abcdef")

	inner := errors.New("sent sk-abcdef0123456789")
	err := &redactedError{text: r.text(inner.Error()), err: inner}
	assert.Equal(t, "sent [REDACTED]", err.Error())
	assert.ErrorIs(t, err, inner)
}

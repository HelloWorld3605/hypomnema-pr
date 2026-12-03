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

	assert.Equal(t, "bad [REDACTED] and [REDACTED] and [REDACTED], [REDACTED] dark",
		r.text("bad Bearer sk-abcdef0123456789 and sk-abcdef0123456789 and cookie-value-0123, abc dark"),
		"a whole value is hidden at any length (abc), a piece of 8 bytes or more on its own, a shorter piece not")
	assert.Equal(t, "header Basic [REDACTED] refused", r.text("header Basic dXNlcjpwYXNz refused"))

	long := r.text(strings.Repeat("x", 600) + "sk-abcdef0123456789")
	assert.LessOrEqual(t, len(long), maxReasonBytes+len("... (cut)"))
	assert.NotContains(t, long, "sk-abcdef")

	inner := errors.New("sent sk-abcdef0123456789")
	err := &redactedError{text: r.text(inner.Error()), err: inner}
	assert.Equal(t, "sent [REDACTED]", err.Error())
	assert.ErrorIs(t, err, inner)
}

// Scenario: a value hidden inside another's placeholder text, or one that overlaps another, stays hidden whole and
// does not garble the placeholder.
func TestHiddenValuesNeverGarbleOneAnother(t *testing.T) {
	t.Parallel()

	r := newRedactor(map[string]string{"A": "E", "B": "TED", "C": "abcdefgh12345678"})

	assert.Equal(t, "x [REDACTED] y", r.text("x abcdefgh12345678 y"))
	assert.Equal(t, "[REDACTED]D", r.text("TEDD"), "a short whole value is hidden, the rest kept")
	assert.Equal(t, "w[REDACTED]st", r.text("wEst"))
}

package listening_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/internal/controlplane/listening"
)

// A 429's Retry-After, as an HTTP date or in seconds, is kept to the time it names, a week included (RFC 9110
// §10.2.3; review rounds 2 and 3 of PR #1321, whose probes went through the forums removed in issue #1373).
func TestARateLimitKeepsTheRetryAfterItNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ after, until string }{
		{start.Add(2 * time.Hour).UTC().Format(http.TimeFormat), start.Add(2 * time.Hour).UTC().Format(time.RFC3339)},
		{start.AddDate(0, 0, 7).UTC().Format(http.TimeFormat), start.AddDate(0, 0, 7).UTC().Format(time.RFC3339)},
		{"604800", start.AddDate(0, 0, 7).UTC().Format(time.RFC3339)},
	} {
		f := listening.HTTPFailure(http.StatusTooManyRequests, http.Header{"Retry-After": {tc.after}}, start)
		assert.Equal(t, listening.CodeRateLimited, f.Code, tc.after)
		assert.Equal(t, tc.until, f.Until.UTC().Format(time.RFC3339), tc.after)
	}
}

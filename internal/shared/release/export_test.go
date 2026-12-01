package release

import (
	"testing"
	"time"
)

// SetRetryWaits shortens the waits between tries for one test, and puts them back after it.
func SetRetryWaits(t testing.TB, waits ...time.Duration) {
	t.Helper()

	was := retryWaits
	retryWaits = waits

	t.Cleanup(func() { retryWaits = was })
}

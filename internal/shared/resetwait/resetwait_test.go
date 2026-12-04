package resetwait

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Scenario: the waits agy's notices name, read as Orca reads them (provider-reset-wait.ts): Go's duration, words
// with "and", a unit run into a word that is not one, and none.
func TestTheWaitANoticeNames(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]time.Duration{
		"⚠ Individual quota reached. Resets in 2h30m0s.":                 2*time.Hour + 30*time.Minute,
		"You have exhausted your quota; retry in 3 hours, and 5 minutes": 3*time.Hour + 5*time.Minute,
		"Resets after 1.5d":   36 * time.Hour,
		"resets in 500ms":     500 * time.Millisecond,
		"Resets in 5 monkeys": 0,
		"no reset here":       0,
	} {
		assert.Equal(t, want, Parse(text), text)
	}
}

package orchestration

import "time"

// The bounds of reading every pull request found for an open Run (issue #2101).
const (
	lookupReadsPerPass    = 50
	lookupReadAgain       = 2 * time.Minute
	lookupRetryAfter      = 10 * time.Minute
	lookupUnreadableAfter = 12
)

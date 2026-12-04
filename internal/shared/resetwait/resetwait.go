// Package resetwait reads the wait a provider's notice names after its reset lead ("Resets in 2h30m0s", "retry in 3
// hours, and 5 minutes"), as Orca reads agy's quota notice (src/main/acp/acp-dialects/provider-reset-wait.ts). The
// model gateway reads it from the failures agy reports through a node (issue #1867), and the node from what a native
// agy worker said when it stopped (issue #1956).
package resetwait

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Orca's reset lead and one part of the wait after it: provider-reset-wait.ts. Go's expressions have no look-ahead:
// a unit followed by a letter is checked after the match, and as the longer names come first, no shorter one could
// have matched there either.
var (
	resetLead = regexp.MustCompile(`(?i)\b(?:resets? (?:in|after)|retry in)\s+`)
	resetPart = regexp.MustCompile(`(?i)^(\d{1,9}(?:\.\d{1,12})?)\s*(milliseconds?|ms|days?|d|hours?|hrs?|h|minutes?|` +
		`mins?|m|seconds?|secs?|s)`)
	resetGlue = regexp.MustCompile(`(?i)^(?:\s*,)?(?:\s*and)?\s*`)
)

// Parse is the wait a notice names after its reset lead, at most six parts; zero when it names none.
func Parse(text string) time.Duration {
	lead := resetLead.FindStringIndex(text)
	if lead == nil {
		return 0
	}

	rest := text[lead[1]:]

	var total time.Duration

	for range 6 {
		m := resetPart.FindStringSubmatchIndex(rest)
		if m == nil || m[1] < len(rest) && isLetter(rest[m[1]]) {
			break
		}

		n, err := strconv.ParseFloat(rest[m[2]:m[3]], 64)
		if err != nil {
			break
		}

		total += time.Duration(n * float64(unit(rest[m[4]:m[5]])))
		rest = rest[m[1]:]
		rest = rest[len(resetGlue.FindString(rest)):]
	}

	return total
}

func isLetter(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }

// unit is one unit's length, as Orca's unitMs: milliseconds first, then minutes before the other m.
func unit(name string) time.Duration {
	u := strings.ToLower(name)

	switch {
	case u == "ms" || strings.HasPrefix(u, "milli"):
		return time.Millisecond
	case strings.HasPrefix(u, "mi") || u == "m":
		return time.Minute
	case strings.HasPrefix(u, "d"):
		return 24 * time.Hour
	case strings.HasPrefix(u, "h"):
		return time.Hour
	default:
		return time.Second
	}
}

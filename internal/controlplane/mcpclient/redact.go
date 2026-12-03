package mcpclient

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A server's error may repeat what it was sent: the SDK puts a JSON-RPC error's message into the error it returns
// (go-sdk mcp/streamable.go:2829-2834, checkResponse), and a server may echo a request's Authorization in it. Before
// an error's text becomes a status, a CLI line, an API field or a log line, each value of the headers sent is
// hidden, whole and in its parts, and any Bearer or Basic credential, as Coder hides an inline server's header
// values in what a model or a viewer sees (coderd/x/chatd/mcpclient/mcpclient.go:953-978, summaryError, and
// :1048-1127, newServerRedactor and redactString). Written here, not copied: Coder's code is AGPL.

const (
	// redacted stands for each value hidden.
	redacted = "[REDACTED]"
	// minSecretBytes is the shortest part of a value hidden on its own: a shorter one is no secret, and hiding it
	// would rewrite ordinary words (Coder's MinSensitiveValueBytes, 8).
	minSecretBytes = 8
	// maxReasonBytes bounds an error's text: a server controls it (Coder's maxSummaryErrorLen, 512).
	maxReasonBytes = 512
)

// credential is a value of an Authorization-like scheme, whatever header or text carries it.
var credential = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)

// redactor hides the values of the headers a server was sent.
type redactor struct{ values []string }

func newRedactor(headers map[string]string) redactor {
	var values []string

	for _, value := range headers {
		values = append(values, value)
		values = append(values, strings.Fields(value)...)

		for _, part := range strings.FieldsFunc(value, func(r rune) bool {
			return unicode.IsSpace(r) || r == ';' || r == ','
		}) {
			values = append(values, part)
			// A name=value part's value alone: the name is no secret.
			if _, v, ok := strings.Cut(part, "="); ok {
				values = append(values, strings.Trim(v, `"`))
			}
		}
	}

	values = slices.DeleteFunc(values, func(v string) bool {
		return len(v) < minSecretBytes || strings.Contains(redacted, v)
	})
	// The longest first, so that a whole value is hidden before one of its parts.
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })

	return redactor{values: slices.Compact(values)}
}

// text is s without a value of the headers sent or a credential, at most maxReasonBytes long. It is cut last, so a
// value cut in two cannot show its start.
func (r redactor) text(s string) string {
	for _, v := range r.values {
		s = strings.ReplaceAll(s, v, redacted)
	}

	s = credential.ReplaceAllString(s, "$1 "+redacted)

	if len(s) <= maxReasonBytes {
		return s
	}

	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut] + "... (cut)"
}

// redactedError is an error whose text is hidden; errors.Is and errors.As still see what it wraps.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

package mcpclient

import (
	"encoding/base64"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// A server's error may repeat what it was sent: the SDK puts a JSON-RPC error's message into the error it returns
// (go-sdk mcp/streamable.go:2829-2834, checkResponse), and a server may echo a request's Authorization in it, as sent
// or encoded. Before an error's text, or a tool's name, becomes a status, a CLI line, an API field or a log line,
// what it holds of the headers sent is hidden. The idea, hiding what an operator supplied from what a server sends
// back, is Coder's (coderd/x/chatd/mcpclient/mcpclient.go, summaryError and newServerRedactor); this code is written
// independently from the rule below, not from Coder's, whose repository is AGPL-3.0.
//
// The rule:
//   - every header value sent is hidden whole, whatever its length, and so are the forms a server may spell it in:
//     percent-encoded (as a query and as a path) and base64 (standard and URL alphabets, padded or not);
//   - each piece of a value is hidden too, a piece being a run of the characters a credential is made of (letters,
//     digits and -._~+/), so that a token found inside "Bearer <token>" or "a=<token>; b=c" is hidden on its own; a
//     piece shorter than minSecretBytes is no secret, and hiding it would blank ordinary words;
//   - whatever follows "Bearer " or "Basic " is hidden, whether it was sent or not;
//   - the places to hide are all found in the text as the server wrote it, then each run of them becomes one
//     placeholder, so that hiding one value can never reveal or garble another; the text is cut last.

const (
	// redacted stands for each run of hidden text.
	redacted = "[REDACTED]"
	// minSecretBytes is the shortest piece of a value hidden on its own (Coder hides nothing shorter than 8 bytes).
	minSecretBytes = 8
	// maxReasonBytes bounds an error's text, which a server controls (Coder's bound for a connect error, 512).
	maxReasonBytes = 512
)

// credential finds the value of an Authorization-like scheme in any text; its first group is the value.
var credential = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+([A-Za-z0-9._~+/=-]+)`)

// redactor hides the values of the headers a server was sent.
type redactor struct{ needles []string }

func newRedactor(headers map[string]string) redactor {
	var needles []string

	add := func(s string) {
		if s != "" {
			needles = append(needles, s)
		}
	}

	for _, value := range headers {
		add(value)
		add(url.QueryEscape(value))
		add(url.PathEscape(value))

		for _, enc := range []*base64.Encoding{
			base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding,
		} {
			add(enc.EncodeToString([]byte(value)))
		}

		for _, piece := range pieces(value) {
			if len(piece) >= minSecretBytes {
				add(piece)
			}
		}
	}

	slices.Sort(needles)

	return redactor{needles: slices.Compact(needles)}
}

// pieces are the runs of credential characters in a value.
func pieces(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		credentialChar := r < utf8.RuneSelf &&
			('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("-._~+/", r))

		return !credentialChar
	})
}

// text is s with what it holds of the headers sent, and any credential, hidden; at most maxReasonBytes long.
func (r redactor) text(s string) string {
	hide := make([]bool, len(s))

	mark := func(from, to int) {
		for i := from; i < to; i++ {
			hide[i] = true
		}
	}

	for _, needle := range r.needles {
		for at := 0; at <= len(s)-len(needle); {
			i := strings.Index(s[at:], needle)
			if i < 0 {
				break
			}

			mark(at+i, at+i+len(needle))
			at += i + 1
		}
	}

	for _, m := range credential.FindAllStringSubmatchIndex(s, -1) {
		mark(m[2], m[3])
	}

	var out strings.Builder

	for i := 0; i < len(s); i++ {
		switch {
		case !hide[i]:
			out.WriteByte(s[i])
		case i == 0 || !hide[i-1]:
			out.WriteString(redacted)
		}
	}

	return cut(out.String())
}

// cut bounds a text at maxReasonBytes, on a rune's start.
func cut(s string) string {
	if len(s) <= maxReasonBytes {
		return s
	}

	end := maxReasonBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}

	return s[:end] + "... (cut)"
}

// redactedError is an error whose text is hidden; errors.Is and errors.As still see what it wraps.
type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }
func (e *redactedError) Unwrap() error { return e.err }

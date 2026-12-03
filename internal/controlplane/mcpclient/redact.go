package mcpclient

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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
//     trimmed of the spaces and tabs around it, which HTTP drops (RFC 9110 §5.5), percent-encoded (as a query and as a
//     path, its hex digits in either case, RFC 3986 §2.1) and base64 (standard and URL alphabets, padded or not);
//   - each piece of a value is hidden too, a piece being a run of the characters a credential is made of (letters,
//     digits and -._~+/), so that a token found inside "Bearer <token>" or "a=<token>; b=c" is hidden on its own; a
//     piece shorter than minSecretBytes is no secret, and hiding it would blank ordinary words;
//   - whatever follows "Bearer " or "Basic " is hidden, whether it was sent or not;
//   - the places to hide are all found in the text as the server wrote it, then each run of them becomes one
//     placeholder, so that hiding one value can never reveal or garble another; the text is cut last. A text is
//     hidden once: hiding a placeholder again would garble it with a value it holds a letter of (issue #1796).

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

// newRedactor hides the values of headers and the other secrets given.
func newRedactor(headers map[string]string, secrets ...string) redactor {
	var needles []string

	add := func(s string) {
		if s != "" {
			needles = append(needles, s, upperEscapes(s))
		}
	}

	for _, sent := range slices.Concat(slices.Collect(maps.Values(headers)), secrets) {
		for _, value := range []string{sent, strings.Trim(sent, " \t")} {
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
func (r redactor) text(s string) string { return cut(r.hide(s)) }

// hide is s with what it holds of the headers sent, and any credential, hidden, whatever its length: a tool's result.
func (r redactor) hide(s string) string {
	hide := make([]bool, len(s))

	mark := func(from, to int) {
		for i := from; i < to; i++ {
			hide[i] = true
		}
	}

	// The escapes' hex digits upper-cased, as url's escapes write them, in a copy as long as s: a needle found in it
	// is hidden at the same place in s.
	for _, in := range []string{s, upperEscapes(s)} {
		for _, needle := range r.needles {
			for at := 0; at <= len(in)-len(needle); {
				i := strings.Index(in[at:], needle)
				if i < 0 {
					break
				}

				mark(at+i, at+i+len(needle))
				at += i + 1
			}
		}
	}

	for _, m := range credential.FindAllStringSubmatchIndex(s, -1) {
		mark(m[2], m[3])
	}

	var out strings.Builder

	for i := range len(s) {
		switch {
		case !hide[i]:
			out.WriteByte(s[i])
		case i == 0 || !hide[i-1]:
			out.WriteString(redacted)
		}
	}

	return out.String()
}

// upperEscapes is s with the hex digits of each percent-escape in upper case; the same length as s.
func upperEscapes(s string) string {
	b := []byte(s)

	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' && isHex(b[i+1]) && isHex(b[i+2]) {
			b[i+1], b[i+2] = upperHex(b[i+1]), upperHex(b[i+2])
		}
	}

	return string(b)
}

func isHex(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

func upperHex(c byte) byte {
	if 'a' <= c && c <= 'f' {
		return c - 'a' + 'A'
	}

	return c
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

// result hides echoes in a tool's payload while preserving the MCP envelope. If redaction changes the encoding
// of a binary payload, the SDK rejects it and the result is replaced by an error.
func (r redactor) result(res *mcp.CallToolResult) *mcp.CallToolResult {
	if len(r.needles) == 0 {
		return res
	}

	raw, err := json.Marshal(res)
	if err != nil {
		return unreadable()
	}

	var tree struct {
		Content           []map[string]any `json:"content"`
		StructuredContent any              `json:"structuredContent,omitempty"`
		Meta              any              `json:"_meta,omitempty"`
		IsError           bool             `json:"isError,omitempty"`
		ResultType        string           `json:"resultType,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&tree); err != nil {
		return unreadable()
	}

	for _, part := range tree.Content {
		for k, v := range part {
			if k != "type" {
				part[k] = r.walk(v, false)
			}
		}
	}
	tree.StructuredContent = r.walk(tree.StructuredContent, false)
	tree.Meta = r.walk(tree.Meta, false)

	if raw, err = json.Marshal(tree); err != nil {
		return unreadable()
	}

	var out mcp.CallToolResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return unreadable()
	}

	return &out
}

// walk hides echoes in server-controlled JSON. Keys containing a credential are removed. A schema keeps its
// type declarations so that redaction of a short header value does not change the declared JSON types.
func (r redactor) walk(v any, schema bool) any {
	switch t := v.(type) {
	case string:
		return r.hide(t)
	case []any:
		for i := range t {
			t[i] = r.walk(t[i], schema)
		}
	case map[string]any:
		for k, inner := range t {
			if schema && k == "type" {
				continue
			}
			if r.hide(k) != k {
				delete(t, k)

				continue
			}

			t[k] = r.walk(inner, schema)
		}
	}

	return v
}

func unreadable() *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: "the tool's result could not be read"}}, IsError: true,
	}
}

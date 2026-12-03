// Package secretmask hides the vault's values an agent has read wherever the control plane keeps or shows agent
// output (issue #1785): a value is replaced by "***", as GitHub Actions' runner masks a job's secrets in its log
// (actions/runner src/Sdk/DTLogging/Logging/SecretMasker.cs:216-300).
//
// A value is registered when an agent reads it, before the read is answered, as the runner adds a job's secrets
// before its first step (src/Runner.Worker/Worker.cs:150-205), OpenClaw registers a resolved secret
// (src/logging/secret-redaction-registry.ts:43) and Hermes the values it applies (agent/redact_secret_sources.py:139).
// The rules are the runner's:
//
//   - the whole value, trimmed, and each of its lines, split on CR and LF and trimmed, are masked
//     (Worker.cs:159-172, ActionCommandManager.cs:440-449);
//   - each is also masked in its JSON string form, as the runner's JsonStringEscape encoder and OpenClaw's
//     jsonEscaped form do, and in its URL-escaped form (the runner's UriDataEscape, OpenClaw's encodeURIComponent);
//   - overlapping matches become one "***" (SecretMasker.cs:255-280).
//
// One departure: a value or line shorter than MinLength is not registered. The runner registers any non-empty value
// and its documentation warns against short ones (actions/toolkit docs/commands.md:66); here the masker runs over
// every chat and transcript of the control plane, not one job's log, so the floor is Hermes's for a known credential
// (agent/redact_secret_sources.py:40, MIN_KNOWN_SECRET_CHARS = 4). OpenClaw's is 6.
package secretmask

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// Mask is what a value is replaced by.
const Mask = "***"

// MinLength is the shortest value or line that is masked.
const MinLength = 4

// Masker holds the values to hide. Its zero value and nil hide nothing.
type Masker struct {
	mu sync.RWMutex
	// values are the forms to hide, longest first, so a value is never cut short by a shorter one it contains.
	values []string
}

// New returns an empty Masker.
func New() *Masker { return &Masker{} }

// Add registers a value read from the vault: the whole value and each of its lines, each with its JSON and URL
// forms.
func (m *Masker) Add(value string) {
	if m == nil {
		return
	}

	forms := map[string]struct{}{}
	add := func(v string) {
		if len(v) < MinLength {
			return
		}

		forms[v] = struct{}{}

		if j := jsonForm(v); j != v {
			forms[j] = struct{}{}
		}

		if u := url.QueryEscape(v); u != v {
			forms[u] = struct{}{}
		}

		if p := url.PathEscape(v); p != v {
			forms[p] = struct{}{}
		}
	}

	add(strings.TrimSpace(value))

	for line := range strings.FieldsFuncSeq(value, func(r rune) bool { return r == '\r' || r == '\n' }) {
		add(strings.TrimSpace(line))
	}

	if len(forms) == 0 {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// A new slice each time: a reader keeps the one it took (snapshot) without holding the lock.
	values := slices.Clone(m.values)

	for f := range forms {
		if !slices.Contains(values, f) {
			values = append(values, f)
		}
	}

	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	m.values = values
}

// jsonForm is v as it is inside a JSON string.
func jsonForm(v string) string {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) < 2 {
		return v
	}

	return string(raw[1 : len(raw)-1])
}

// Len is how many forms are registered.
func (m *Masker) Len() int {
	if m == nil {
		return 0
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return len(m.values)
}

func (m *Masker) snapshot() []string {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.values
}

// String hides every registered value in s.
func (m *Masker) String(s string) string {
	values := m.snapshot()
	if len(values) == 0 || s == "" {
		return s
	}

	type span struct{ start, end int }

	var spans []span

	for _, v := range values {
		for from := 0; from <= len(s)-len(v); {
			i := strings.Index(s[from:], v)
			if i < 0 {
				break
			}

			spans = append(spans, span{from + i, from + i + len(v)})
			from += i + 1
		}
	}

	if len(spans) == 0 {
		return s
	}

	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })

	var b strings.Builder

	at := 0

	for i := 0; i < len(spans); {
		start, end := spans[i].start, spans[i].end

		for i++; i < len(spans) && spans[i].start <= end; i++ {
			end = max(end, spans[i].end)
		}

		b.WriteString(s[at:start])
		b.WriteString(Mask)
		at = end
	}

	b.WriteString(s[at:])

	return b.String()
}

// JSON hides every registered value in a JSON document and keeps it valid JSON. The text is masked first; when
// that broke the document (a value that spans its structure), each string in it is masked instead.
func (m *Masker) JSON(raw []byte) []byte {
	if m.Len() == 0 || len(raw) == 0 {
		return raw
	}

	masked := m.String(string(raw))
	if masked == string(raw) {
		return raw
	}

	if json.Valid([]byte(masked)) || !json.Valid(raw) {
		return []byte(masked)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		return []byte(masked)
	}

	out, err := json.Marshal(m.walk(v))
	if err != nil {
		return []byte(masked)
	}

	return out
}

// walk masks each string of a decoded JSON value, its keys included.
func (m *Masker) walk(v any) any {
	switch t := v.(type) {
	case string:
		return m.String(t)
	case []any:
		for i := range t {
			t[i] = m.walk(t[i])
		}

		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[m.String(k)] = m.walk(val)
		}

		return out
	default:
		return v
	}
}

// Handler wraps a log handler so that no record it writes holds a registered value: its message and every string
// attribute, as the runner masks every line it writes to a job's log (SecretMasker.MaskSecrets on each).
func (m *Masker) Handler(h slog.Handler) slog.Handler { return &handler{m: m, next: h} }

type handler struct {
	m    *Masker
	next slog.Handler
}

func (h *handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if h.m.Len() == 0 {
		return h.next.Handle(ctx, r)
	}

	out := slog.NewRecord(r.Time, r.Level, h.m.String(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a))

		return true
	})

	return h.next.Handle(ctx, out)
}

func (h *handler) attr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()

	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, h.m.String(v.String()))
	case slog.KindGroup:
		group := v.Group()
		attrs := make([]any, 0, len(group))

		for _, g := range group {
			attrs = append(attrs, h.attr(g))
		}

		return slog.Group(a.Key, attrs...)
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, h.m.String(err.Error()))
		}

		return a
	default:
		return a
	}
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	masked := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		masked = append(masked, h.attr(a))
	}

	return &handler{m: h.m, next: h.next.WithAttrs(masked)}
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{m: h.m, next: h.next.WithGroup(name)}
}

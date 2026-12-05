// Package secretmask hides the vault's values an agent has read wherever the control plane keeps or shows agent
// output (issue #1785): a value is replaced by "***", as GitHub Actions' runner masks a job's secrets in its log
// (actions/runner src/Sdk/DTLogging/Logging/SecretMasker.cs:216-300).
//
// A value is registered when an agent reads it, before the read is answered, as the runner adds a job's secrets
// before its first step (src/Runner.Worker/Worker.cs:150-205), OpenClaw registers a resolved secret
// (src/logging/secret-redaction-registry.ts:43) and Hermes the values it applies (agent/redact_secret_sources.py:139).
// The rules are the runner's:
//
//   - any non-empty value, trimmed, and each of its non-empty lines, split on CR and LF and trimmed, are masked,
//     however short (SecretMasker.cs:78-84, Worker.cs:159-172, ActionCommandManager.cs:440-449); the runner's
//     documentation only warns against short values (actions/toolkit docs/commands.md:66);
//   - each is also masked in its JSON string form, as the runner's JsonStringEscape encoder and OpenClaw's
//     jsonEscaped form do, and in its URL-escaped form (the runner's UriDataEscape, OpenClaw's encodeURIComponent);
//   - overlapping matches become one "***" (SecretMasker.cs:255-280).
//
// Text that streams in pieces is masked with a Stream, which holds back what may still become a value, as the runner
// masks whole lines (it masks each line it writes). Text that was cut is masked with Head or Tail, which also hide a
// piece of a value at the cut: masking comes before cutting wherever the control plane cuts, and these cover a cut
// made elsewhere (a node's, a background command's).
package secretmask

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// Mask is what a value is replaced by.
const Mask = "***"

// Form is one string a value is masked as: the value, one of its lines, or the JSON or URL form of either. Of says
// which, for a placeholder that names it ("value", "line 2", "value json").
type Form struct {
	Text string
	Of   string
}

// Forms are the strings a value is masked as, each once, the whole value first.
func Forms(value string) []Form {
	var out []Form

	seen := map[string]bool{}
	add := func(text, of string) {
		if text == "" || seen[text] {
			return
		}

		seen[text] = true
		out = append(out, Form{Text: text, Of: of})
	}
	both := func(text, of string) {
		add(text, of)
		add(jsonForm(text), of+" json")
		add(jsonEscaped(text), of+" json")
		add(url.QueryEscape(text), of+" url")
		add(url.PathEscape(text), of+" path")
	}

	both(strings.TrimSpace(value), "value")

	if strings.ContainsAny(value, "\r\n") {
		n := 0
		for line := range strings.FieldsFuncSeq(value, func(r rune) bool { return r == '\r' || r == '\n' }) {
			n++
			both(strings.TrimSpace(line), "line "+strconv.Itoa(n))
		}
	}

	return out
}

// Masker holds the values to hide. Its zero value and nil hide nothing.
type Masker struct {
	mu sync.RWMutex
	// values are the forms to hide, longest first, so a value is never cut short by a shorter one it contains.
	values []string
}

// New returns an empty Masker.
func New() *Masker { return &Masker{} }

// Add registers a value read from the vault: every one of its Forms.
func (m *Masker) Add(value string) {
	if m == nil {
		return
	}

	forms := Forms(value)
	if len(forms) == 0 {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// A new slice each time: a reader keeps the one it took (snapshot) without holding the lock.
	values := slices.Clone(m.values)

	for _, f := range forms {
		if !slices.Contains(values, f.Text) {
			values = append(values, f.Text)
		}
	}

	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	m.values = values
}

// jsonForm is v as it is inside a JSON string, with <, > and & as they are: the form a document this package
// encodes holds (SetEscapeHTML(false)).
func jsonForm(v string) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}

	return htmlEscapes.Replace(string(raw[1 : len(raw)-1]))
}

// jsonEscaped is v inside a JSON string as encoding/json writes it by default, <, > and & escaped.
func jsonEscaped(v string) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}

	return string(raw[1 : len(raw)-1])
}

// htmlEscapes undoes encoding/json's escapes of <, > and &.
var htmlEscapes = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&")

// Len is how many forms are registered.
func (m *Masker) Len() int { return len(m.snapshot()) }

func (m *Masker) snapshot() []string {
	if m == nil {
		return nil
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.values
}

type span struct{ start, end int }

// spans are where the values are in s, in order and merged where they touch or overlap.
func spans(values []string, s string) []span {
	var found []span

	for _, v := range values {
		for from := 0; from <= len(s)-len(v); {
			i := strings.Index(s[from:], v)
			if i < 0 {
				break
			}

			found = append(found, span{from + i, from + i + len(v)})
			from += i + 1
		}
	}

	return merge(found)
}

func merge(found []span) []span {
	if len(found) == 0 {
		return nil
	}

	slices.SortFunc(found, func(a, b span) int { return a.start - b.start })

	out := []span{found[0]}

	for _, sp := range found[1:] {
		last := &out[len(out)-1]
		if sp.start <= last.end {
			last.end = max(last.end, sp.end)

			continue
		}

		out = append(out, sp)
	}

	return out
}

// replace puts Mask in place of each span.
func replace(s string, sp []span) string {
	if len(sp) == 0 {
		return s
	}

	var b strings.Builder

	at := 0

	for _, x := range sp {
		b.WriteString(s[at:x.start])
		b.WriteString(Mask)
		at = x.end
	}

	b.WriteString(s[at:])

	return b.String()
}

// String hides every registered value in s.
func (m *Masker) String(s string) string {
	values := m.snapshot()
	if len(values) == 0 || s == "" {
		return s
	}

	return replace(s, spans(values, s))
}

// Found says whether data holds a registered value.
func (m *Masker) Found(data []byte) bool {
	for _, v := range m.snapshot() {
		if bytes.Contains(data, []byte(v)) {
			return true
		}
	}

	return false
}

// Head hides every registered value in s, the beginning of a longer text cut after it, and the beginning of a value
// that the cut left at its end.
func (m *Masker) Head(s string) string {
	values := m.snapshot()
	if len(values) == 0 || s == "" {
		return s
	}

	k := 0

	for _, v := range values {
		for n := min(len(v)-1, len(s)); n > k; n-- {
			if strings.HasSuffix(s, v[:n]) {
				k = n

				break
			}
		}
	}

	found := spans(values, s)
	if k > 0 {
		found = merge(append(found, span{len(s) - k, len(s)}))
	}

	return replace(s, found)
}

// Tail hides every registered value in s, the end of a longer text cut before it, and the end of a value that the
// cut left at its start.
func (m *Masker) Tail(s string) string {
	values := m.snapshot()
	if len(values) == 0 || s == "" {
		return s
	}

	k := 0

	for _, v := range values {
		for n := min(len(v)-1, len(s)); n > k; n-- {
			if strings.HasPrefix(s, v[len(v)-n:]) {
				k = n

				break
			}
		}
	}

	found := spans(values, s)
	if k > 0 {
		found = merge(append(found, span{0, k}))
	}

	return replace(s, found)
}

// JSON hides every registered value in the string values of a JSON document; its keys, numbers and structure stay,
// so a short value that is also a key or a word of a protocol breaks nothing. A document that is not JSON is masked
// as text.
func (m *Masker) JSON(raw []byte) []byte {
	if m.Len() == 0 || len(raw) == 0 {
		return raw
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return []byte(m.String(string(raw)))
	}

	changed := false
	v = m.walk(v, &changed)

	if !changed {
		return raw
	}

	var b bytes.Buffer

	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return []byte(m.String(string(raw)))
	}

	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// Value hides every registered value in the strings of a decoded JSON value, its map keys left as they are.
func (m *Masker) Value(v any) any {
	changed := false

	return m.walk(v, &changed)
}

func (m *Masker) walk(v any, changed *bool) any {
	switch t := v.(type) {
	case string:
		out := m.String(t)
		if out != t {
			*changed = true
		}

		return out
	case []any:
		for i := range t {
			t[i] = m.walk(t[i], changed)
		}

		return t
	case map[string]any:
		for k, val := range t {
			t[k] = m.walk(val, changed)
		}

		return t
	default:
		return v
	}
}

// Stream masks text that comes in pieces, such as a model's reply as it is written: a value split across two pieces
// is masked whole. It holds back the end of what it was given that may still become a value, and gives it with the
// next piece or Flush.
type Stream struct {
	m    *Masker
	held string
}

// Stream starts masking a text that comes in pieces.
func (m *Masker) Stream() *Stream { return &Stream{m: m} }

// Write takes the next piece and returns what is now safe to show.
func (st *Stream) Write(piece string) string {
	st.held += piece

	values := st.m.snapshot()
	if len(values) == 0 {
		out := st.held
		st.held = ""

		return out
	}

	// A value starting before cut fits whole in held, so whether it is there is known.
	cut := len(st.held) - (len(values[0]) - 1)
	if cut <= 0 {
		return ""
	}

	found := spans(values, st.held)
	for _, sp := range found {
		if sp.start < cut && cut < sp.end {
			cut = sp.start
		}
	}

	for cut > 0 && !utf8.RuneStart(st.held[cut]) {
		cut--
	}

	out := st.held[:cut]
	st.held = st.held[cut:]

	return replace(out, spans(values, out))
}

// Flush returns what is held, masked: the text ended.
func (st *Stream) Flush() string {
	out := st.m.String(st.held)
	st.held = ""

	return out
}

// Handler wraps a log handler so that no record it writes holds a registered value: its message and every string
// attribute, as the runner masks every line it writes to a job's log (SecretMasker.MaskSecrets on each).
func (m *Masker) Handler(h slog.Handler) slog.Handler { return &handler{m: m, next: h} }

type handler struct {
	m    *Masker
	next slog.Handler
	// goas retains WithAttrs/WithGroup layers so pre-attached logger.With fields are masked against the current
	// masker snapshot at Handle time, even when With was called before a secret was read (issue #2020).
	goas []groupOrAttrs
}

type groupOrAttrs struct {
	group string
	attrs []slog.Attr
}

func (h *handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	masking := h.m.Len() > 0

	next := h.next
	for _, g := range h.goas {
		if g.group != "" {
			next = next.WithGroup(g.group)

			continue
		}

		if !masking {
			next = next.WithAttrs(g.attrs)

			continue
		}

		masked := make([]slog.Attr, 0, len(g.attrs))
		for _, a := range g.attrs {
			masked = append(masked, h.attr(a))
		}

		next = next.WithAttrs(masked)
	}

	if !masking {
		return next.Handle(ctx, r)
	}

	out := slog.NewRecord(r.Time, r.Level, h.m.String(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.attr(a))

		return true
	})

	return next.Handle(ctx, out)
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

		// Any other value (a list of filters, a struct) is written as text when it holds a value, masked
		// (review round 1 of PR #1789: Superset's filters, a []string).
		text := fmt.Sprint(v.Any())
		if masked := h.m.String(text); masked != text {
			return slog.String(a.Key, masked)
		}

		return a
	default:
		return a
	}
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}

	goas := make([]groupOrAttrs, len(h.goas), len(h.goas)+1)
	copy(goas, h.goas)
	goas = append(goas, groupOrAttrs{attrs: slices.Clone(attrs)})

	return &handler{m: h.m, next: h.next, goas: goas}
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}

	goas := make([]groupOrAttrs, len(h.goas), len(h.goas)+1)
	copy(goas, h.goas)
	goas = append(goas, groupOrAttrs{group: name})

	return &handler{m: h.m, next: h.next, goas: goas}
}

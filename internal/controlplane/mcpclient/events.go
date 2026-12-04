package mcpclient

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The Events extension (SEP-3415, io.modelcontextprotocol/events; issue #1772, decision 20), webhook delivery only,
// as OpenClaw's mcp-events (extensions/mcp-events/src/protocol.ts:11-12, "OpenAI's webhook profile") and Hermes
// (tools/mcp/events.py:1-10, "Delivery modes poll and push are not implemented") implement it: the control plane
// calls events/list and events/subscribe with a callback URL of its own and a whsec_ secret it made, and the server
// POSTs each event there, signed per Standard Webhooks. Poll and push (events/poll, events/stream), which fast-agent
// implements (fast_agent/mcp/events_subscriptions.py), are not: each needs a loop or a held stream per event type,
// and the control plane, which has a public https address, is the receiver the webhook mode is made for.
//
// The wire is the extension's beta specification (experimental-ext-triggers-events,
// specification/beta/events/events.mdx at c77b843): the capability is a key of capabilities.extensions (lines 38-75),
// events/subscribe and events/unsubscribe carry the Mcp-Name header (lines 736-745), and a delivery is a signed POST
// whose body is an event occurrence or a control envelope (lines 494-535).

const (
	// EventsExtensionID names the extension in capabilities.extensions.
	EventsExtensionID = "io.modelcontextprotocol/events"

	// MaxEventBodyBytes bounds a delivery's body: the specification's delivery profile (events.mdx, "Body size")
	// and OpenClaw's MAX_EVENT_BYTES (protocol.ts:13), 256 KiB. A larger one is refused with 413, which a server
	// does not retry.
	MaxEventBodyBytes = 256 << 10

	// maxEventPages bounds the pages of events/list read, as Hermes reads at most 20 (events.py:43,
	// _MAX_LIST_PAGES); maxEventTypes the types kept, as OpenClaw refuses a page of more than 1000
	// (protocol.ts:236).
	maxEventPages = 20
	maxEventTypes = 1000

	// maxEventText bounds an event's id, a webhook's id and an event's name, OpenClaw's boundedString default
	// (protocol.ts:45-47, 1024 bytes), and maxEventCursor a cursor (protocol.ts:186, 16 KiB).
	maxEventText   = 1024
	maxEventCursor = 16 << 10

	// webhookTolerance is how far a delivery's webhook-timestamp may be from now: Standard Webhooks' five minutes,
	// as the specification (events.mdx, "Signature scheme") and OpenClaw (protocol.ts:15, MAX_CLOCK_SKEW_MS) take.
	webhookTolerance = 5 * time.Minute

	// secretBytes is the length of a signing secret: 32 random bytes, as OpenClaw (protocol.ts:103-105) and
	// Hermes (events.py:60-63) make theirs, inside the 24 to 64 bytes the specification asks for.
	secretBytes = 32
	// secretPrefix starts a Standard Webhooks symmetric secret.
	secretPrefix = "whsec_"

	// Methods of the extension.
	methodEventsList        = "events/list"
	methodEventsSubscribe   = "events/subscribe"
	methodEventsUnsubscribe = "events/unsubscribe"
)

// The extension's error codes (events.mdx, "Error Handling"; fast-agent events_extension.py:25-29). A subscribe or
// a refresh refused with one of the terminal ones cannot succeed as asked: access was revoked, the event type is
// gone, the server does not offer what it asks, or the arguments no longer validate (Hermes events.py:38-42,
// _TERMINAL_REFRESH_CODES).
const (
	EventsNotFound            = -32023
	EventsForbidden           = -32024
	EventsResourceExhausted   = -32025
	EventsUnsupported         = -32026
	EventsCallbackEndpointErr = -32027
)

// ErrEventsUnsupported says the server does not advertise the extension in 2026-07-28 or later, so no events/*
// request may be sent to it (events.mdx, "Fallback").
var ErrEventsUnsupported = errors.New("the server offers no events")

// EventType is one type of event a server lists (events/list).
type EventType struct {
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Delivery      []string        `json:"delivery"`
	InputSchema   json.RawMessage `json:"inputSchema,omitempty"`
	PayloadSchema json.RawMessage `json:"payloadSchema,omitempty"`
}

// Webhook says whether the type is delivered by webhook, the only mode the control plane takes.
func (t EventType) Webhook() bool { return slices.Contains(t.Delivery, "webhook") }

// TakesNoArguments says whether a subscription with no arguments is valid for the type: its inputSchema accepts
// {}, as OpenClaw validates the arguments it subscribes with against it before subscribing (service.ts:331-335). The
// control plane subscribes to a server's events without filters; a type that needs one is not subscribed.
func (t EventType) TakesNoArguments() bool {
	if len(t.InputSchema) == 0 || string(t.InputSchema) == "null" {
		return true
	}

	var schema jsonschema.Schema
	if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
		return false
	}

	resolved, err := schema.Resolve(nil)
	if err != nil {
		return false
	}

	return resolved.Validate(map[string]any{}) == nil
}

type eventsListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type eventsListResult struct {
	mcp.ResultBase
	Events     []EventType `json:"events"`
	NextCursor string      `json:"nextCursor,omitempty"`
}

type webhookDelivery struct {
	Mode   string `json:"mode,omitempty"`
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

type eventsSubscribeParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments map[string]any  `json:"arguments"`
	Delivery  webhookDelivery `json:"delivery"`
	Cursor    *string         `json:"cursor"`
	MaxAgeMs  int64           `json:"maxAgeMs,omitempty"`
	TTLMs     int64           `json:"ttlMs,omitempty"`
}

type eventsSubscribeResult struct {
	mcp.ResultBase
	ID            string  `json:"id"`
	RefreshBefore *string `json:"refreshBefore"`
	Cursor        *string `json:"cursor"`
	Truncated     bool    `json:"truncated"`
}

type eventsUnsubscribeParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments map[string]any  `json:"arguments"`
	Delivery  webhookDelivery `json:"delivery"`
}

type eventsEmptyResult struct {
	mcp.ResultBase
}

// addEventMethods registers the extension's requests on a client before it connects.
func addEventMethods(client *mcp.Client) error {
	if err := mcp.AddSendingCustomMethod[*eventsListParams, *eventsListResult](client, methodEventsList); err != nil {
		return err
	}

	if err := mcp.AddSendingCustomMethod[*eventsSubscribeParams, *eventsSubscribeResult](client,
		methodEventsSubscribe); err != nil {
		return err
	}

	return mcp.AddSendingCustomMethod[*eventsUnsubscribeParams, *eventsEmptyResult](client, methodEventsUnsubscribe)
}

// mcpNameKey carries the Mcp-Name header of an events/* request to the transport (authWatch.RoundTrip): the SDK
// sets it for tools/call, prompts/get and resources/read only (go-sdk mcp/streamable_headers.go:36-56).
type mcpNameKey struct{}

// headerName is a name as the Mcp-Name header carries it: as it is when it is plain ASCII a header may hold, else
// Base64 between =?base64? and ?= (go-sdk mcp/streamable_headers.go:30-31, the transport's sentinel).
func headerName(name string) string {
	plain := name != "" && name == strings.TrimSpace(name)

	for i := 0; plain && i < len(name); i++ {
		plain = name[i] >= 0x20 && name[i] < 0x7f
	}

	if plain {
		return name
	}

	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(name)) + "?="
}

// SupportsEvents says whether the server advertised the extension, in 2026-07-28 or later, which the extension is
// defined for (events.mdx:21): OpenClaw asks for both before it subscribes (service.ts:301-312).
func (s *Session) SupportsEvents() bool {
	if s.Protocol() < "2026-07-28" {
		return false
	}

	settings, ok := s.capabilities().Extensions[EventsExtensionID].(map[string]any)

	return ok && settings != nil
}

// ListEvents reads the server's event types, every page, at most maxEventPages of them, bounded by the server's
// connect timeout. A cursor given twice ends the listing with an error, as OpenClaw's (service.ts:325-327).
func (s *Session) ListEvents(ctx context.Context) ([]EventType, error) {
	if !s.SupportsEvents() {
		return nil, ErrEventsUnsupported
	}

	ctx, cancel := context.WithTimeout(ctx, s.server.connectTimeout())
	defer cancel()

	var (
		out    []EventType
		cursor string
		seen   = map[string]bool{}
	)

	for range maxEventPages {
		res, err := mcp.CallCustomMethod[*eventsListParams, *eventsListResult](ctx, s.cs, methodEventsList,
			&eventsListParams{Cursor: cursor})
		if err != nil {
			return nil, s.auth.explain("listing the events", err)
		}

		for _, t := range res.Events {
			if t.Name == "" || len(t.Name) > maxEventText || !utf8.ValidString(t.Name) {
				return nil, errors.New("listing the events: the server listed an event without a valid name")
			}

			if len(out) == maxEventTypes {
				return nil, fmt.Errorf("listing the events: the server lists more than %d", maxEventTypes)
			}

			out = append(out, t)
		}

		if res.NextCursor == "" {
			return out, nil
		}

		if seen[res.NextCursor] {
			return nil, errors.New("listing the events: the server gave the same page twice")
		}

		seen[res.NextCursor] = true
		cursor = res.NextCursor
	}

	return out, nil
}

// Subscription is one events/subscribe: an event type, with no arguments, delivered to URL signed with Secret,
// from Cursor (nil is from now), replaying at most MaxAge, for a lifetime of TTL that the server may shorten.
type Subscription struct {
	Name   string
	URL    string
	Secret string
	Cursor *string
	MaxAge time.Duration
	TTL    time.Duration
}

// Subscribed is what the server granted: its id of the subscription, when it must be refreshed (nil: never), the
// cursor safe to keep and whether delivery starts later than the cursor asked.
type Subscribed struct {
	ID            string
	RefreshBefore *time.Time
	Cursor        *string
	Truncated     bool
}

// Subscribe subscribes to, or refreshes, one event type, within the server's call timeout: the server verifies
// the callback (a signed challenge to URL) before it answers, so the receiver must know Secret already.
func (s *Session) Subscribe(ctx context.Context, sub Subscription) (Subscribed, error) {
	if !s.SupportsEvents() {
		return Subscribed{}, ErrEventsUnsupported
	}

	ctx, cancel := context.WithTimeout(context.WithValue(ctx, mcpNameKey{}, sub.Name), s.server.callTimeout())
	defer cancel()

	res, err := mcp.CallCustomMethod[*eventsSubscribeParams, *eventsSubscribeResult](ctx, s.cs,
		methodEventsSubscribe, &eventsSubscribeParams{
			Name: sub.Name, Arguments: map[string]any{}, Cursor: sub.Cursor,
			Delivery: webhookDelivery{Mode: "webhook", URL: sub.URL, Secret: sub.Secret},
			MaxAgeMs: sub.MaxAge.Milliseconds(), TTLMs: sub.TTL.Milliseconds(),
		})
	if err != nil {
		return Subscribed{}, s.auth.explain("subscribing to "+sub.Name, err)
	}

	got := Subscribed{ID: res.ID, Truncated: res.Truncated}

	if res.Cursor != nil && *res.Cursor != "" {
		if len(*res.Cursor) > maxEventCursor {
			return Subscribed{}, fmt.Errorf("subscribing to %s: the server's cursor is longer than %d bytes",
				sub.Name, maxEventCursor)
		}

		got.Cursor = res.Cursor
	}

	if res.RefreshBefore != nil {
		at, err := time.Parse(time.RFC3339Nano, *res.RefreshBefore)
		if err != nil {
			return Subscribed{}, fmt.Errorf("subscribing to %s: the server's refreshBefore is not a time", sub.Name)
		}

		got.RefreshBefore = &at
	}

	return got, nil
}

// Unsubscribe ends a subscription at once (events/unsubscribe); a server that no longer has it answers NotFound,
// which is no failure (Hermes events.py:406-408).
func (s *Session) Unsubscribe(ctx context.Context, name, url string) error {
	if !s.SupportsEvents() {
		return ErrEventsUnsupported
	}

	ctx, cancel := context.WithTimeout(context.WithValue(ctx, mcpNameKey{}, name), s.server.callTimeout())
	defer cancel()

	_, err := mcp.CallCustomMethod[*eventsUnsubscribeParams, *eventsEmptyResult](ctx, s.cs,
		methodEventsUnsubscribe, &eventsUnsubscribeParams{
			Name: name, Arguments: map[string]any{}, Delivery: webhookDelivery{URL: url},
		})
	if err != nil && EventErrorCode(err) != EventsNotFound {
		return s.auth.explain("unsubscribing from "+name, err)
	}

	return nil
}

// EventErrorCode is the JSON-RPC code of a server's error, or 0 when err holds none.
func EventErrorCode(err error) int64 {
	var wire *jsonrpc.Error
	if errors.As(err, &wire) {
		return wire.Code
	}

	return 0
}

// TerminalEventError says the server refused a subscription in a way that asking again cannot change (Hermes
// events.py:38-42, _TERMINAL_REFRESH_CODES).
func TerminalEventError(err error) bool {
	switch EventErrorCode(err) {
	case EventsForbidden, EventsNotFound, EventsUnsupported, jsonrpc.CodeInvalidParams:
		return true
	}

	return false
}

// NewWebhookSecret makes a Standard Webhooks symmetric secret: whsec_ and the base64 of 32 random bytes, as OpenClaw
// (protocol.ts:103-105) and Hermes (events.py:60-63) make theirs.
func NewWebhookSecret() string {
	raw := make([]byte, secretBytes)
	_, _ = rand.Read(raw) // crypto/rand.Read never fails (Go 1.24).

	return secretPrefix + base64.StdEncoding.EncodeToString(raw)
}

// ErrWebhookAuth says a delivery's signature, or its headers, do not verify.
var ErrWebhookAuth = errors.New("the delivery's signature does not verify")

var unixSeconds = regexp.MustCompile(`^\d{1,12}$`)

// VerifyWebhook checks a delivery's Standard Webhooks signature over its raw body with secret, before anything of
// it is read, as OpenClaw's verifyWebhook (protocol.ts:114-158): webhook-id at most maxEventText bytes,
// webhook-timestamp in Unix seconds within webhookTolerance of now, and one v1 signature of the space-separated
// ones that is HMAC-SHA256(secret, id.timestamp.body), compared in constant time. It returns the webhook-id.
func VerifyWebhook(header http.Header, body []byte, secret string, now time.Time) (string, error) {
	id, stamp, signatures := header.Get("Webhook-Id"), header.Get("Webhook-Timestamp"),
		header.Get("Webhook-Signature")

	if id == "" || len(id) > maxEventText || !unixSeconds.MatchString(stamp) || signatures == "" ||
		len(signatures) > 4096 {
		return "", ErrWebhookAuth
	}

	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return "", ErrWebhookAuth
	}

	if skew := now.Sub(time.Unix(seconds, 0)); skew > webhookTolerance || skew < -webhookTolerance {
		return "", ErrWebhookAuth
	}

	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, secretPrefix))
	if err != nil || !strings.HasPrefix(secret, secretPrefix) || len(key) < 24 || len(key) > 64 {
		return "", ErrWebhookAuth
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + stamp + "."))
	mac.Write(body)
	want := mac.Sum(nil)

	matched := 0

	for _, signature := range strings.Fields(signatures) {
		got, ok := strings.CutPrefix(signature, "v1,")
		if !ok {
			continue
		}

		decoded, err := base64.StdEncoding.DecodeString(got)
		if err != nil || len(decoded) != sha256.Size {
			continue
		}

		matched |= subtle.ConstantTimeCompare(decoded, want)
	}

	if matched != 1 {
		return "", ErrWebhookAuth
	}

	return id, nil
}

// SignWebhook is the signature header a server sends a body with, for a test's fake server.
func SignWebhook(secret, id string, at time.Time, body []byte) http.Header {
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, secretPrefix))
	stamp := strconv.FormatInt(at.Unix(), 10)

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + stamp + "."))
	mac.Write(body)

	header := http.Header{}
	header.Set("Webhook-Id", id)
	header.Set("Webhook-Timestamp", stamp)
	header.Set("Webhook-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	header.Set("Content-Type", "application/json")

	return header
}

// The kinds of a delivery's body (events.mdx, "Non-event webhook bodies").
const (
	DeliveryEvent        = "event"
	DeliveryVerification = "verification"
	DeliveryGap          = "gap"
	DeliveryTerminated   = "terminated"
)

// Delivery is a verified delivery's body: an event occurrence, or a control envelope.
type Delivery struct {
	// Kind is DeliveryEvent, DeliveryVerification, DeliveryGap or DeliveryTerminated.
	Kind string
	// EventID, Name, Timestamp and Data are an event's; Data is its payload as the server sent it.
	EventID   string
	Name      string
	Timestamp string
	Data      map[string]any
	// Cursor is the position safe to keep after it, for an event or a gap; nil when the type has no replay.
	Cursor *string
	// Challenge is a verification's nonce, echoed back.
	Challenge string
	// ErrorCode and ErrorMessage are a termination's error.
	ErrorCode    int64
	ErrorMessage string
}

// ErrBadDelivery says a verified body is not one the extension defines.
var ErrBadDelivery = errors.New("the delivery is not an event the extension defines")

var isoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$`)

// ParseDelivery reads a verified body: a control envelope has a top-level type; an event has an eventId, the name
// of its type, an ISO 8601 timestamp, an object of data and a cursor that is null or a string, each bounded as
// OpenClaw's parseCallback bounds them (protocol.ts:161-204). The payload's schema is not checked: the data is shown
// to a Bot as untrusted data whatever its shape.
func ParseDelivery(body []byte) (Delivery, error) {
	if !utf8.Valid(body) {
		return Delivery{}, ErrBadDelivery
	}

	var raw struct {
		Type      *string         `json:"type"`
		Challenge string          `json:"challenge"`
		EventID   string          `json:"eventId"`
		Name      string          `json:"name"`
		Timestamp string          `json:"timestamp"`
		Data      json.RawMessage `json:"data"`
		Cursor    *string         `json:"cursor"`
		Error     *struct {
			Code    int64  `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()

	if err := decoder.Decode(&raw); err != nil {
		return Delivery{}, ErrBadDelivery
	}

	if raw.Cursor != nil && len(*raw.Cursor) > maxEventCursor {
		return Delivery{}, ErrBadDelivery
	}

	if raw.Cursor != nil && *raw.Cursor == "" {
		raw.Cursor = nil
	}

	if raw.Type != nil {
		switch *raw.Type {
		case DeliveryVerification:
			if raw.Challenge == "" || len(raw.Challenge) > 4096 {
				return Delivery{}, ErrBadDelivery
			}

			return Delivery{Kind: DeliveryVerification, Challenge: raw.Challenge}, nil
		case DeliveryGap:
			return Delivery{Kind: DeliveryGap, Cursor: raw.Cursor}, nil
		case DeliveryTerminated:
			d := Delivery{Kind: DeliveryTerminated}
			if raw.Error != nil {
				d.ErrorCode, d.ErrorMessage = raw.Error.Code, raw.Error.Message
			}

			return d, nil
		}

		return Delivery{}, ErrBadDelivery
	}

	if raw.EventID == "" || len(raw.EventID) > maxEventText || raw.Name == "" || len(raw.Name) > maxEventText ||
		!isoTime.MatchString(raw.Timestamp) {
		return Delivery{}, ErrBadDelivery
	}

	if _, err := time.Parse(time.RFC3339Nano, raw.Timestamp); err != nil {
		return Delivery{}, ErrBadDelivery
	}

	var data map[string]any

	dataDecoder := json.NewDecoder(bytes.NewReader(raw.Data))
	dataDecoder.UseNumber()

	if err := dataDecoder.Decode(&data); err != nil || data == nil {
		return Delivery{}, ErrBadDelivery
	}

	return Delivery{
		Kind: DeliveryEvent, EventID: raw.EventID, Name: raw.Name, Timestamp: raw.Timestamp, Data: data,
		Cursor: raw.Cursor,
	}, nil
}

// Redactor hides what a server was sent of a credential, the headers, the access tokens and the other secrets of
// Server, and any value after Bearer or Basic, in what the server sends back (redact.go): an event's payload.
type Redactor struct{ r redactor }

// Redactor is the server's: its headers, its secrets, and the extra values given.
func (s Server) Redactor(extra ...string) Redactor {
	return Redactor{r: newRedactor(s.Headers, append(slices.Clone(s.Secrets), extra...)...)}
}

// Hide is text with each credential hidden, whatever its length.
func (r Redactor) Hide(text string) string { return r.r.hide(text) }

// HideValue is a decoded JSON value with each credential in its strings hidden, and each key that holds one
// removed.
func (r Redactor) HideValue(v any) any { return r.r.walk(v, false) }

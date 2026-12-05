package routinestore

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// Event trigger sources and kinds (issue #1983; Orca src/shared/automation-event-triggers.ts:18-49).
const (
	EventSourceGitHub = "github"
	EventSourceInbox  = "inbox"

	GitHubEventPROpened        = "pr_opened"
	GitHubEventPRPushed        = "pr_pushed"
	GitHubEventPRMerged        = "pr_merged"
	GitHubEventPRClosed        = "pr_closed"
	GitHubEventCIFailed        = "ci_failed"
	GitHubEventCIPassed        = "ci_passed"
	GitHubEventIssueOpened     = "issue_opened"
	GitHubEventIssueLabeled    = "issue_labeled"
	GitHubEventComment         = "comment"
	GitHubEventReviewSubmitted = "review_submitted"

	InboxEventItemCreated = "item_created"
)

// Limits and defaults for event triggers (issue #1983).
const (
	// MaxTriggersPerRoutine caps the number of event triggers on one Routine
	// (Orca src/shared/automation-event-triggers.ts:219, MAX_AUTOMATION_EVENT_TRIGGERS).
	MaxTriggersPerRoutine = 20
	// MaxTriggerFilterItems, MaxTriggerIDLength and MaxTriggerFilterLength bound trigger filter fields
	// (Orca src/shared/automation-trigger-filters.ts:5-7).
	MaxTriggerFilterItems  = 10
	MaxTriggerIDLength     = 128
	MaxTriggerFilterLength = 200
	// MaxRunEventKeys bounds the folded/superseded event keys remembered on a run for deduplication
	// (Orca src/shared/automation-event-triggers.ts:221, MAX_RUN_EVENT_KEYS).
	MaxRunEventKeys = 50
	// MaxEventTextLength bounds untrusted event text quoted into a Routine prompt
	// (Orca src/shared/automation-event-triggers.ts:222, MAX_AUTOMATION_EVENT_TEXT_LENGTH).
	MaxEventTextLength = 4096
	// DefaultDebounceSeconds and DefaultMaxWaitSeconds bound per-trigger event coalescing
	// (Hermes gateway/platforms/webhook_coalesce.py:22-23).
	DefaultDebounceSeconds = 30
	DefaultMaxWaitSeconds  = 300
	MaxDebounceSeconds     = 3600
	// EventRateLimit and EventRateWindow cap how many event-triggered runs a Routine may start per minute
	// (Hermes gateway/platforms/webhook.py:67,239).
	EventRateLimit  = 30
	EventRateWindow = time.Minute
	// RecentEventDedupRuns is how many recent event runs of a Routine are scanned for duplicate event keys.
	RecentEventDedupRuns = 50
)

var allowedEventKinds = map[string][]string{
	EventSourceGitHub: {
		GitHubEventPROpened,
		GitHubEventPRPushed,
		GitHubEventPRMerged,
		GitHubEventPRClosed,
		GitHubEventCIFailed,
		GitHubEventCIPassed,
		GitHubEventIssueOpened,
		GitHubEventIssueLabeled,
		GitHubEventComment,
		GitHubEventReviewSubmitted,
	},
	EventSourceInbox: {
		InboxEventItemCreated,
	},
}

// AllowsFromOwner reports whether a trigger kind may opt into matching the owner's own events.
// By default owner/bot events are dropped to prevent self-trigger loops; only github.pr_opened may opt in
// (Orca src/shared/automation-event-triggers.ts:51-62, OWN_EVENT_KINDS).
func AllowsFromOwner(source, kind string) bool {
	return source == EventSourceGitHub && kind == GitHubEventPROpened
}

// ValidEventKind reports whether (source, kind) is a supported v1 Routine event trigger.
func ValidEventKind(source, kind string) bool {
	kinds, ok := allowedEventKinds[source]

	return ok && slices.Contains(kinds, kind)
}

// EventTrigger is one declarative event rule on a Routine (issue #1983; Orca automation-event-triggers.ts:107-137).
type EventTrigger struct {
	ID              string   `json:"id,omitempty"`
	Source          string   `json:"source"`
	Kind            string   `json:"kind"`
	In              []string `json:"in,omitempty"`
	Subject         string   `json:"subject,omitempty"`
	Label           string   `json:"label,omitempty"`
	TextContains    string   `json:"text_contains,omitempty"`
	From            []string `json:"from,omitempty"`
	ExceptFrom      []string `json:"except_from,omitempty"`
	FromOwner       bool     `json:"from_owner,omitempty"`
	DebounceSeconds int      `json:"debounce_seconds,omitempty"`
	MaxWaitSeconds  int      `json:"max_wait_seconds,omitempty"`
}

// IncomingEvent is a normalized external or internal event evaluated against Routine triggers.
type IncomingEvent struct {
	Source         string    `json:"source"`
	Kind           string    `json:"kind"`
	Key            string    `json:"key"`
	Subject        string    `json:"subject,omitempty"`
	OccurredAt     time.Time `json:"occurred_at"`
	Actor          string    `json:"actor,omitempty"`
	ActorID        string    `json:"actor_id,omitempty"`
	ActorIsBot     bool      `json:"actor_is_bot,omitempty"`
	FromOwner      bool      `json:"from_owner,omitempty"`
	Place          string    `json:"place,omitempty"`
	URL            string    `json:"url,omitempty"`
	Labels         []string  `json:"labels,omitempty"`
	Text           string    `json:"text,omitempty"`
	CoalescedCount int       `json:"coalesced_count,omitempty"`
	TriggerID      string    `json:"trigger_id,omitempty"`
}

// CheckTriggers validates and normalizes a Routine's event triggers.
func CheckTriggers(triggers []EventTrigger) ([]EventTrigger, error) {
	if len(triggers) == 0 {
		return nil, nil
	}

	if len(triggers) > MaxTriggersPerRoutine {
		return nil, fmt.Errorf("%w: a routine can have at most %d event triggers",
			storeerr.ErrInvalid, MaxTriggersPerRoutine)
	}

	out := make([]EventTrigger, len(triggers))
	seenIDs := make(map[string]struct{}, len(triggers))

	for i, t := range triggers {
		norm, err := checkTrigger(t)
		if err != nil {
			return nil, err
		}

		if norm.ID != "" {
			if _, dup := seenIDs[norm.ID]; dup {
				return nil, fmt.Errorf("%w: duplicate event trigger id %q", storeerr.ErrInvalid, norm.ID)
			}

			seenIDs[norm.ID] = struct{}{}
		}

		out[i] = norm
	}

	return out, nil
}

func checkTrigger(t EventTrigger) (EventTrigger, error) {
	t.ID = strings.TrimSpace(t.ID)
	t.Source = strings.TrimSpace(t.Source)
	t.Kind = strings.TrimSpace(t.Kind)
	t.Subject = strings.TrimSpace(t.Subject)
	t.Label = strings.TrimSpace(t.Label)
	t.TextContains = strings.TrimSpace(t.TextContains)

	if !ValidEventKind(t.Source, t.Kind) {
		return t, fmt.Errorf("%w: unsupported event trigger %q.%q", storeerr.ErrInvalid, t.Source, t.Kind)
	}

	if len(t.ID) > MaxTriggerIDLength {
		return t, fmt.Errorf("%w: trigger id exceeds %d characters", storeerr.ErrInvalid, MaxTriggerIDLength)
	}

	var err error
	if t.In, err = checkTriggerList("in", t.In); err != nil {
		return t, err
	}

	if t.From, err = checkTriggerList("from", t.From); err != nil {
		return t, err
	}

	if t.ExceptFrom, err = checkTriggerList("except_from", t.ExceptFrom); err != nil {
		return t, err
	}

	switch {
	case len(t.Subject) > MaxTriggerFilterLength:
		return t, fmt.Errorf("%w: trigger subject exceeds %d characters", storeerr.ErrInvalid, MaxTriggerFilterLength)
	case len(t.Label) > MaxTriggerFilterLength:
		return t, fmt.Errorf("%w: trigger label exceeds %d characters", storeerr.ErrInvalid, MaxTriggerFilterLength)
	case len(t.TextContains) > MaxTriggerFilterLength:
		return t, fmt.Errorf("%w: trigger text_contains exceeds %d characters", storeerr.ErrInvalid, MaxTriggerFilterLength)
	case t.Label != "" && t.Source != EventSourceGitHub:
		return t, fmt.Errorf("%w: label filter is only supported for github events", storeerr.ErrInvalid)
	case t.FromOwner && !AllowsFromOwner(t.Source, t.Kind):
		return t, fmt.Errorf("%w: from_owner is only allowed on github.pr_opened", storeerr.ErrInvalid)
	case t.DebounceSeconds < 0 || t.MaxWaitSeconds < 0:
		return t, fmt.Errorf("%w: debounce_seconds and max_wait_seconds must be non-negative", storeerr.ErrInvalid)
	case t.DebounceSeconds == 0 && t.MaxWaitSeconds > 0:
		return t, fmt.Errorf("%w: max_wait_seconds requires debounce_seconds > 0", storeerr.ErrInvalid)
	case t.DebounceSeconds > MaxDebounceSeconds || t.MaxWaitSeconds > MaxDebounceSeconds:
		return t, fmt.Errorf("%w: debounce_seconds and max_wait_seconds must be at most %d",
			storeerr.ErrInvalid, MaxDebounceSeconds)
	}

	if t.DebounceSeconds > 0 {
		if t.MaxWaitSeconds == 0 {
			t.MaxWaitSeconds = max(DefaultMaxWaitSeconds, t.DebounceSeconds)
		} else if t.MaxWaitSeconds < t.DebounceSeconds {
			return t, fmt.Errorf("%w: max_wait_seconds (%d) must be at least debounce_seconds (%d)",
				storeerr.ErrInvalid, t.MaxWaitSeconds, t.DebounceSeconds)
		}
	}

	return t, nil
}

func checkTriggerList(name string, items []string) ([]string, error) {
	if len(items) == 0 {
		return nil, nil
	}

	if len(items) > MaxTriggerFilterItems {
		return nil, fmt.Errorf("%w: trigger %s can have at most %d entries",
			storeerr.ErrInvalid, name, MaxTriggerFilterItems)
	}

	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			return nil, fmt.Errorf("%w: trigger %s entries cannot be empty", storeerr.ErrInvalid, name)
		}

		if len(v) > MaxTriggerIDLength {
			return nil, fmt.Errorf("%w: trigger %s entry exceeds %d characters",
				storeerr.ErrInvalid, name, MaxTriggerIDLength)
		}

		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}

	return out, nil
}

// Matches evaluates whether ev satisfies this trigger's source, kind, loop-prevention, and filter predicates
// (Orca src/main/connector-cloud/connector-triggers.ts:65-80, automation-trigger-filters.ts:4-58).
func (t EventTrigger) Matches(ev IncomingEvent) bool {
	if t.Source != ev.Source || t.Kind != ev.Kind {
		return false
	}

	// Loop prevention: always drop bot/non-user events; drop owner's own events unless explicitly opted in
	// on an allowed kind (githubapp/calls.go:142-148; Orca connector-triggers.ts:70-72).
	if ev.ActorIsBot {
		return false
	}

	if ev.FromOwner && (!t.FromOwner || !AllowsFromOwner(t.Source, t.Kind)) {
		return false
	}

	if len(t.ExceptFrom) > 0 && matchesActor(t.ExceptFrom, ev.ActorID, ev.Actor) {
		return false
	}

	if len(t.From) > 0 || t.FromOwner {
		allowed := (t.FromOwner && ev.FromOwner) || matchesActor(t.From, ev.ActorID, ev.Actor)
		if !allowed {
			return false
		}
	}

	if len(t.In) > 0 && !containsFold(t.In, ev.Place) {
		return false
	}

	if t.Subject != "" && !strings.EqualFold(t.Subject, ev.Subject) {
		return false
	}

	if t.Label != "" && !containsFold(ev.Labels, t.Label) {
		return false
	}

	if t.TextContains != "" && !strings.Contains(strings.ToLower(ev.Text), strings.ToLower(t.TextContains)) {
		return false
	}

	return true
}

func matchesActor(list []string, actorID, actor string) bool {
	for _, item := range list {
		if (actorID != "" && strings.EqualFold(item, actorID)) || (actor != "" && strings.EqualFold(item, actor)) {
			return true
		}
	}

	return false
}

func containsFold(list []string, target string) bool {
	if target == "" {
		return false
	}

	for _, item := range list {
		if strings.EqualFold(item, target) {
			return true
		}
	}

	return false
}

// sameTriggers reports whether two trigger lists are equivalent (ignoring IDs if both empty).
func sameTriggers(a, b []EventTrigger) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i].Source != b[i].Source || a[i].Kind != b[i].Kind ||
			a[i].Subject != b[i].Subject || a[i].Label != b[i].Label ||
			a[i].TextContains != b[i].TextContains || a[i].FromOwner != b[i].FromOwner ||
			a[i].DebounceSeconds != b[i].DebounceSeconds || a[i].MaxWaitSeconds != b[i].MaxWaitSeconds ||
			!slices.Equal(a[i].In, b[i].In) || !slices.Equal(a[i].From, b[i].From) ||
			!slices.Equal(a[i].ExceptFrom, b[i].ExceptFrom) {
			return false
		}
	}

	return true
}

// RunHasEventKey reports whether key matches either eventKey or any key in eventKeysJSON
// (Orca src/shared/automation-event-triggers.ts:243-245, runHasEvent).
func RunHasEventKey(eventKey, eventKeysJSON, key string) bool {
	if key == "" {
		return false
	}

	if eventKey == key {
		return true
	}

	if eventKeysJSON == "" {
		return false
	}

	var keys []string
	if err := json.Unmarshal([]byte(eventKeysJSON), &keys); err != nil {
		return false
	}

	return slices.Contains(keys, key)
}

// FoldEvent folds incoming into current, keeping the latest event by OccurredAt and remembering the older
// event's key up to MaxRunEventKeys (Orca src/shared/automation-event-triggers.ts:251-262, withFoldedEvent).
func FoldEvent(current IncomingEvent, currentKeys []string, incoming IncomingEvent) (IncomingEvent, []string) {
	latest, older := incoming, current
	if !current.OccurredAt.IsZero() && current.OccurredAt.After(incoming.OccurredAt) {
		latest, older = current, incoming
	}

	count := max(current.CoalescedCount, 1) + max(incoming.CoalescedCount, 1)
	latest.CoalescedCount = count

	keys := slices.Clone(currentKeys)
	if older.Key != "" && older.Key != latest.Key && !slices.Contains(keys, older.Key) {
		keys = append(keys, older.Key)
	}

	if len(keys) > MaxRunEventKeys {
		keys = keys[len(keys)-MaxRunEventKeys:]
	}

	return latest, keys
}

// TruncateEventText truncates s to at most maxRunes runes on a valid UTF-8 boundary.
func TruncateEventText(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}

	var count int
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}

		count++
	}

	return s
}

func marshalStringSlice(items []string) string {
	if len(items) == 0 {
		return "[]"
	}

	raw, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}

	return string(raw)
}

func unmarshalStringSlice(raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}

	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}

	return out
}

// TriggerFromRow converts a sqlc RoutineTrigger row to an EventTrigger.
func TriggerFromRow(row store.RoutineTrigger) EventTrigger {
	return EventTrigger{
		ID:              row.ID,
		Source:          row.Source,
		Kind:            row.Kind,
		In:              unmarshalStringSlice(row.InJson),
		Subject:         row.Subject,
		Label:           row.Label,
		TextContains:    row.TextContains,
		From:            unmarshalStringSlice(row.FromJson),
		ExceptFrom:      unmarshalStringSlice(row.ExceptFromJson),
		FromOwner:       row.FromOwner == 1,
		DebounceSeconds: int(row.DebounceSeconds),
		MaxWaitSeconds:  int(row.MaxWaitSeconds),
	}
}

func replaceTriggersTx(ctx context.Context, q *store.Queries, now int64, routineID string, triggers []EventTrigger,
	newID func(prefix string) string,
) error {
	if err := q.DeleteRoutineTriggers(ctx, routineID); err != nil {
		return fmt.Errorf("clearing triggers of routine %s: %w", routineID, err)
	}

	for _, t := range triggers {
		id := t.ID
		if id == "" {
			id = newID("trg")
		}

		if err := q.InsertRoutineTrigger(ctx, store.InsertRoutineTriggerParams{
			ID:              id,
			RoutineID:       routineID,
			Source:          t.Source,
			Kind:            t.Kind,
			InJson:          marshalStringSlice(t.In),
			Subject:         t.Subject,
			Label:           t.Label,
			TextContains:    t.TextContains,
			FromJson:        marshalStringSlice(t.From),
			ExceptFromJson:  marshalStringSlice(t.ExceptFrom),
			FromOwner:       boolInt(t.FromOwner),
			DebounceSeconds: int64(t.DebounceSeconds),
			MaxWaitSeconds:  int64(t.MaxWaitSeconds),
			Now:             now,
		}); err != nil {
			return fmt.Errorf("saving trigger %s of routine %s: %w", id, routineID, err)
		}
	}

	return nil
}

func loadTriggers(ctx context.Context, q *store.Queries, routineID string) ([]EventTrigger, error) {
	rows, err := q.ListRoutineTriggers(ctx, routineID)
	if err != nil {
		return nil, fmt.Errorf("listing triggers of routine %s: %w", routineID, err)
	}

	if len(rows) == 0 {
		return nil, nil
	}

	out := make([]EventTrigger, len(rows))
	for i, row := range rows {
		out[i] = TriggerFromRow(row)
	}

	return out, nil
}

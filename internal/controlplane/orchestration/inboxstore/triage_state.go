package inboxstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/storeerr"
)

// TriageLarkPart records where a capped Lark read stopped within one chat or thread.
type TriageLarkPart struct {
	Chat   string   `json:"chat"`
	Before int64    `json:"before"`
	Seen   []string `json:"seen,omitempty"`
}

// TriageSpanGap records an unread time span left by a capped run so the next run resumes without missing or
// double-counting messages.
type TriageSpanGap struct {
	After   string          `json:"after"`
	Before  string          `json:"before"`
	Seen    []string        `json:"seen,omitempty"`
	Done    []string        `json:"done,omitempty"`
	Part    *TriageLarkPart `json:"part,omitempty"`
	Threads [][2]string     `json:"threads,omitempty"`
	Offset  int             `json:"offset,omitempty"`
	Skip    int             `json:"skip,omitempty"`
}

// TriageSourceState is one source's high-water mark and any unread gaps below it.
type TriageSourceState struct {
	Mark string          `json:"mark"`
	Gaps []TriageSpanGap `json:"gaps,omitempty"`
}

// UnmarshalJSON accepts both the current object shape {"mark": ..., "gaps": ...} and the legacy string timestamp
// shape written by early versions of new-messages.mjs.
func (s *TriageSourceState) UnmarshalJSON(data []byte) error {
	var mark string
	if err := json.Unmarshal(data, &mark); err == nil {
		s.Mark = mark
		s.Gaps = nil

		return nil
	}

	type alias TriageSourceState

	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}

	*s = TriageSourceState(a)

	return nil
}

// TriageCarriedConversation is a conversation that did not fit into a run's batch and is carried to the next check.
type TriageCarriedConversation struct {
	Where   string   `json:"where"`
	Account string   `json:"account,omitempty"`
	Chat    string   `json:"chat,omitempty"`
	Name    string   `json:"name,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	Bot     bool     `json:"bot,omitempty"`
	Count   int      `json:"count,omitempty"`
	Mine    int      `json:"mine,omitempty"`
	From    []string `json:"from,omitempty"`
	Latest  string   `json:"latest,omitempty"`
	Rank    int      `json:"rank"`
}

// TriageState is the persisted state of one triage Routine's pre-run check (issue #1814): when each source was last
// read, any unread gaps left by caps, carried conversations, and when the Bot was last woken.
type TriageState struct {
	Sources   map[string]TriageSourceState `json:"sources,omitempty"`
	Carry     []TriageCarriedConversation  `json:"carry,omitempty"`
	Woke      string                       `json:"woke,omitempty"`
	UpdatedAt time.Time                    `json:"-"`
}

// TriageState returns the persisted pre-check state for a Routine, or an empty state when never saved.
func (s *Store) TriageState(ctx context.Context, routineID string) (TriageState, error) {
	if strings.TrimSpace(routineID) == "" {
		return TriageState{}, fmt.Errorf("%w: routine id is required", storeerr.ErrInvalid)
	}

	row, err := s.read().GetInboxTriageState(ctx, routineID)
	if errors.Is(err, sql.ErrNoRows) {
		return TriageState{Sources: map[string]TriageSourceState{}}, nil
	}

	if err != nil {
		return TriageState{}, fmt.Errorf("reading inbox triage state for %s: %w", routineID, err)
	}

	var out TriageState
	if err := json.Unmarshal([]byte(row.StateJson), &out); err != nil {
		return TriageState{}, fmt.Errorf("decoding inbox triage state for %s: %w", routineID, err)
	}

	if out.Sources == nil {
		out.Sources = map[string]TriageSourceState{}
	}

	out.UpdatedAt = time.UnixMilli(row.UpdatedAt).UTC()

	return out, nil
}

// SaveTriageState persists the pre-check state for a Routine.
func (s *Store) SaveTriageState(ctx context.Context, routineID string, state TriageState) error {
	if strings.TrimSpace(routineID) == "" {
		return fmt.Errorf("%w: routine id is required", storeerr.ErrInvalid)
	}

	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encoding inbox triage state for %s: %w", routineID, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		return q.UpsertInboxTriageState(ctx, store.UpsertInboxTriageStateParams{
			RoutineID: routineID, StateJson: string(raw), Now: now,
		})
	})
	if err != nil {
		return fmt.Errorf("saving inbox triage state for %s: %w", routineID, err)
	}

	return nil
}
